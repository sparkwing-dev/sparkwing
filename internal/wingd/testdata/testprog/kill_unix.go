//go:build !windows

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	flag "github.com/spf13/pflag"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func runKillMode(mode string, args []string) bool {
	// hack: Go 1.26 and 1.27 can freeze a program that blocks in a system call as a collection starts, until the
	// next timer is due (golang/go#81759). A pending timer ends the freeze. Remove it once Go is fixed.
	go func() {
		for range time.Tick(100 * time.Millisecond) {
		}
	}()
	switch mode {
	case "controller":
		runController(args)
	case "runner":
		runRunner(args)
	default:
		return false
	}
	return true
}

func say(format string, args ...any) { fmt.Printf(format+"\n", args...) }

// safety: standard input ends when the test process dies, so no helper outlives its test.
func readCommands(handle func(verb string, args []string)) {
	input := bufio.NewScanner(os.Stdin)
	for input.Scan() {
		fields := strings.Fields(input.Text())
		handle(fields[0], fields[1:])
	}
}

type fixedMachine struct{ cores float64 }

func (m fixedMachine) Sample() (wingd.HostStat, error) {
	return wingd.HostStat{TotalCores: m.cores, TotalMemoryBytes: 8 << 30, FreeMemoryBytes: 8 << 30}, nil
}

// safety: gatedStore stops the controller inside the save that records one step of one run,
// before or after that save is durable, so its reply is not sent until the test says so.
type gatedStore struct {
	*store.Store
	mu     sync.Mutex
	when   string
	run    string
	step   string
	resume chan struct{}
}

func (s *gatedStore) arm(when, run, step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.when, s.run, s.step = when, run, step
}

func (s *gatedStore) SaveMachineAdmissionWithArrivals(ctx context.Context, data []byte, arrivals map[string]uint64) error {
	s.mu.Lock()
	when := ""
	if s.when != "" && recordsStep(data, s.run, s.step) {
		when, s.when = s.when, ""
	}
	s.mu.Unlock()
	hold := func(at string) {
		if when == at {
			say("HELD")
			<-s.resume
		}
	}
	hold("before")
	err := s.Store.SaveMachineAdmissionWithArrivals(ctx, data, arrivals)
	say("SAVED")
	hold("after")
	return err
}

func recordsStep(data []byte, run, step string) bool {
	var state struct {
		Tickets []struct {
			Active         bool `json:"active"`
			MeasurementPID int  `json:"measurement_pid"`
			Input          struct {
				Request wingwire.AdmissionRequest `json:"request"`
			} `json:"input"`
		} `json:"tickets"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		fail("decode admission state: %v", err)
	}
	for _, ticket := range state.Tickets {
		if string(ticket.Input.Request.RunID) != run {
			continue
		}
		switch step {
		case "requested":
			return true
		case "registered":
			return ticket.MeasurementPID != 0
		case "released":
			return !ticket.Active
		}
	}
	return false
}

func runController(args []string) {
	fs := flag.NewFlagSet("controller", flag.ExitOnError)
	home := fs.String("home", "", "")
	cores := fs.Float64("cores", 0, "")
	ahead := fs.Duration("ahead", 0, "how far this controller's clock runs ahead of real time")
	_ = fs.Parse(args)

	state, err := store.Open(context.Background(), filepath.Join(*home, "state.db"))
	if err != nil {
		fail("open state: %v", err)
	}
	gate := &gatedStore{Store: state, resume: make(chan struct{})}
	var offset atomic.Int64
	offset.Store(int64(*ahead))
	d, err := wingd.New(wingd.Config{
		Home: *home, Version: "v1.0.0", HeadroomFraction: -1,
		Sampler: fixedMachine{cores: *cores}, AdmissionStore: gate,
		Now:  func() time.Time { return time.Now().Add(time.Duration(offset.Load())) },
		Logf: func(format string, a ...any) { fmt.Fprintf(os.Stderr, "controller: "+format+"\n", a...) },
	})
	if err != nil {
		fail("new controller: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	go func() {
		defer stop()
		readCommands(func(verb string, args []string) {
			switch verb {
			case "gate":
				gate.arm(args[0], args[1], args[2])
				say("GATED")
			case "resume":
				gate.resume <- struct{}{}
			case "advance":
				step, err := time.ParseDuration(args[0])
				if err != nil {
					fail("advance: %v", err)
				}
				offset.Add(int64(step))
				say("ADVANCED")
			}
		})
	}()
	go func() {
		<-d.Ready()
		say("READY")
	}()
	if err := errors.Join(d.Run(ctx), state.Close()); err != nil {
		fail("controller: %v", err)
	}
}

// safety: coreClaims are kernel locks, one per core of the machine. A job inherits its runner's
// locks, so a core is free only when no process that was granted it is left.
type coreClaims []*os.File

func claimCores(dir string, want int) (coreClaims, bool) {
	paths, err := filepath.Glob(filepath.Join(dir, "core-*"))
	if err != nil {
		fail("list cores: %v", err)
	}
	var held coreClaims
	for _, path := range paths {
		if len(held) == want {
			break
		}
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			fail("open core: %v", err)
		}
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = file.Close()
			continue
		}
		held = append(held, file)
	}
	return held, len(held) == want
}

func (c coreClaims) drop() {
	for _, file := range c {
		_ = file.Close()
	}
}

// safety: like a real job process it does nothing until its runner has registered it, and
// ends if the runner dies first. After that only "finish" or a kill ends it, not a dead runner.
const jobScript = `
read -r go || exit 0
sleep 120 </dev/null >/dev/null 2>&1 &
work=$!
echo $work
if read -r finish; then kill $work; fi
wait
`

type runnerJob struct {
	group *procgroup.Group
	stdin io.WriteCloser
}

func startJob(lease *client.Lease, claims coreClaims, started *atomic.Pointer[runnerJob]) (*runnerJob, error) {
	cmd := exec.Command("/bin/sh", "-c", jobScript)
	cmd.ExtraFiles = claims
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	group, err := procgroup.StartSession(cmd)
	if err != nil {
		return nil, err
	}
	job := &runnerJob{group: group, stdin: stdin}
	started.Store(job)
	say("STARTED %d", group.ID())
	if err := lease.TrackProcess(context.Background(), group.ID()); err != nil {
		return job, fmt.Errorf("register job: %w", err)
	}
	if _, err := io.WriteString(stdin, "go\n"); err != nil {
		return job, fmt.Errorf("start job: %w", err)
	}
	var work int
	if _, err := fmt.Fscan(stdout, &work); err != nil {
		return job, fmt.Errorf("job did not start work: %w", err)
	}
	say("RUNNING %d", work)
	return job, nil
}

// safety: runRunner drives the real admission client through one job, one step per command.
// A silent runner stays alive but never watches its lease and never notices its job end.
func runRunner(args []string) {
	fs := flag.NewFlagSet("runner", flag.ExitOnError)
	home := fs.String("home", "", "")
	run := fs.String("run", "", "")
	cores := fs.Int("cores", 0, "")
	silent := fs.Bool("silent", false, "")
	_ = fs.Parse(args)

	cl, err := client.EnsureDaemon(context.Background(), client.Options{
		Home: *home, Version: "v1.0.0",
		Spawn: func(string, string) error { return errors.New("the test starts the controller") },
	})
	if err != nil {
		fail("connect: %v", err)
	}
	say("CONNECTED")
	commands := make(chan string, 4)
	var started atomic.Pointer[runnerJob]
	go func() {
		readCommands(func(verb string, _ []string) { commands <- verb })
		if job := started.Load(); job != nil {
			_ = job.group.Kill()
		}
		os.Exit(0)
	}()
	next := func(want string) {
		if got := <-commands; got != want {
			fail("runner %s: command %q, want %q", *run, got, want)
		}
	}
	next("request")
	var queued sync.Once
	lease, err := cl.Acquire(context.Background(), wingwire.AdmissionRequest{
		RunID: wingwire.HolderRef(*run), CostSource: wingwire.CostSourcePin,
		Resources: wingwire.HostResources{Cores: float64(*cores)},
	}, func(wingwire.Queued) { queued.Do(func() { say("QUEUED") }) })
	if err != nil {
		say("LOST acquire: %v", err)
		return
	}
	claims, free := claimCores(*home, *cores)
	if !free {
		say("OVERCOMMITTED %d of %d cores were free", len(claims), *cores)
	}
	say("GRANTED")
	if !*silent {
		go func() {
			if err := lease.WatchControl(func(c wingwire.Cancel) { say("LOST cancelled: %s", c.Reason) }); err != nil {
				say("LOST watch: %v", err)
			}
		}()
	}

	next("start")
	job, err := startJob(lease, claims, &started)
	if err != nil {
		say("JOB-ERR %v", err)
	}
	if *silent {
		claims.drop()
		select {}
	}
	if job != nil {
		finish := make(chan struct{})
		go func() {
			next("finish")
			_, _ = io.WriteString(job.stdin, "finish\n")
			close(finish)
		}()
		<-job.group.LeaderExited()
		if err := job.group.Finish(context.Background(), 0); errors.Is(err, procgroup.ErrCleanup) {
			fail("finish job: %v", err)
		}
		claims.drop()
		say("DONE")
		<-finish
	}
	next("release")
	if err := lease.Release(); err != nil {
		say("RELEASE-LOST %v", err)
	} else {
		say("RELEASED")
	}
	select {}
}
