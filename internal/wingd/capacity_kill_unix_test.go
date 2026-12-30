//go:build !windows

package wingd_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/client"
)

const (
	killMachineCores = 3
	// safety: the controller sweeps once a second and a client redials at most a second apart, so capacity
	// returns in about two seconds; the rest is room for a loaded machine.
	killReturnBound = 10 * time.Second
	killStepBound   = 20 * time.Second
	killWatchPeriod = 2500 * time.Millisecond
	killWorkers     = 8
)

// safety: killProcess is one helper this test started. Its output is kept, so a wait never misses a line.
type killProcess struct {
	t      *testing.T
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan struct{}

	mu      sync.Mutex
	lines   []string
	changed chan struct{}
	news    chan<- struct{}
}

func startKillProcess(t *testing.T, news chan<- struct{}, name, home string, args ...string) *killProcess {
	t.Helper()
	p := &killProcess{t: t, name: name, exited: make(chan struct{}), changed: make(chan struct{}), news: news}
	p.cmd = exec.Command(buildFixture(t), args...)
	p.cmd.Env = append(os.Environ(), "HOME="+home, "SPARKWING_HOME="+home)
	stdin, err := p.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	p.stdin = stdin
	// safety: a job never holds these pipes, so reading them ends when the helper does.
	output, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	p.cmd.Stderr = &stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.exited)
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			p.mu.Lock()
			p.lines = append(p.lines, scanner.Text())
			close(p.changed)
			p.changed = make(chan struct{})
			p.mu.Unlock()
			select {
			case p.news <- struct{}{}:
			default:
			}
		}
		_ = p.cmd.Wait()
	}()
	t.Cleanup(func() {
		if t.Failed() {
			// safety: SIGQUIT makes a stuck helper print what every goroutine waits for.
			_ = p.cmd.Process.Signal(syscall.SIGQUIT)
			dump, cancel := context.WithTimeout(context.Background(), killStepBound/4)
			select {
			case <-p.exited:
			case <-dump.Done():
			}
			cancel()
		}
		p.kill()
		if t.Failed() {
			t.Logf("%s said %q\n%s", name, p.lines, stderr.String())
		}
	})
	return p
}

func (p *killProcess) kill() {
	_ = p.cmd.Process.Kill()
	<-p.exited
}

func (p *killProcess) send(command string) {
	p.t.Helper()
	if _, err := io.WriteString(p.stdin, command+"\n"); err != nil {
		p.t.Fatalf("send %q to %s: %v", command, p.name, err)
	}
}

func (p *killProcess) said(prefix string) (count int, last string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, line := range p.lines {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			count, last = count+1, strings.TrimSpace(rest)
		}
	}
	return count, last
}

func (p *killProcess) expect(prefix string, nth int, within time.Duration) string {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), within)
	defer cancel()
	for {
		p.mu.Lock()
		changed := p.changed
		p.mu.Unlock()
		if count, rest := p.said(prefix); count >= nth {
			return rest
		}
		select {
		case <-changed:
		case <-p.exited:
			if count, rest := p.said(prefix); count >= nth {
				return rest
			}
			p.t.Fatalf("%s exited before saying %q", p.name, prefix)
		case <-ctx.Done():
			p.t.Fatalf("%s did not say %q within %s", p.name, prefix, within)
		}
	}
}

type osProcess struct {
	pid   int
	birth string
}

func (p osProcess) alive() bool {
	birth, err := procgroup.LiveProcessBirth(p.pid)
	return p.pid != 0 && err == nil && birth == p.birth
}

type killRunner struct {
	*killProcess
	leader, work osProcess
	jobKilled    bool
	sent         int
}

func (r *killRunner) identify(prefix string) osProcess {
	r.t.Helper()
	var p osProcess
	if _, err := fmt.Sscan(r.expect(prefix, 1, killStepBound), &p.pid); err != nil {
		r.t.Fatal(err)
	}
	birth, err := procgroup.ProcessBirth(p.pid)
	if err != nil {
		r.t.Fatalf("%s: identify job process: %v", r.name, err)
	}
	p.birth = birth
	return p
}

var killRunnerCommands = []string{"request", "start", "finish", "release"}

func (r *killRunner) advance(command string) {
	r.t.Helper()
	for r.sent <= slices.Index(killRunnerCommands, command) {
		switch killRunnerCommands[r.sent] {
		case "start":
			r.expect("GRANTED", 1, killStepBound)
		case "release":
			r.expect("DONE", 1, killStepBound)
		}
		r.sent++
		r.send(killRunnerCommands[r.sent-1])
		if r.sent-1 == 1 {
			r.leader = r.identify("STARTED ")
			leader := r.leader
			r.t.Cleanup(func() {
				if err := procgroup.KillSession(procgroup.SessionIdentity{LeaderPID: leader.pid, SessionID: leader.pid, BirthToken: leader.birth}); err != nil {
					r.t.Errorf("stop %s job: %v", r.name, err)
				}
			})
		}
	}
}

func (r *killRunner) running() {
	r.t.Helper()
	r.advance("start")
	if r.work.pid == 0 {
		r.work = r.identify("RUNNING ")
	}
}

func (r *killRunner) working() bool {
	return r.work.pid != 0 && (r.leader.alive() || r.work.alive())
}

func (r *killRunner) killJob() {
	r.t.Helper()
	r.jobKilled = true
	killOnly(r.t, r.leader)
}

func (r *killRunner) complete() {
	r.t.Helper()
	if !r.jobKilled {
		r.running()
	}
	r.advance("release")
	r.expect("RELEASED", 1, killStepBound)
}

// safety: storedAdmission is this test's own reading of what the controller made durable.
type storedAdmission struct {
	Snapshot struct {
		LeaseSeq int `json:"lease_seq"`
		Leases   []struct {
			ID         string `json:"id"`
			RequestID  string `json:"request_id"`
			MilliCores int    `json:"milli_cores"`
		} `json:"leases"`
		Waiters []struct {
			RequestID string `json:"request_id"`
		} `json:"waiters"`
	} `json:"snapshot"`
	Tickets []struct {
		Active         bool `json:"active"`
		MeasurementPID int  `json:"measurement_pid"`
		Input          struct {
			Request struct {
				RunID string `json:"run_id"`
			} `json:"request"`
		} `json:"input"`
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	} `json:"tickets"`
}

func (s storedAdmission) holds(run string) bool {
	for _, lease := range s.Snapshot.Leases {
		if lease.RequestID == run {
			return true
		}
	}
	return false
}

func (s storedAdmission) waiting() []string {
	runs := []string{}
	for _, waiter := range s.Snapshot.Waiters {
		runs = append(runs, waiter.RequestID)
	}
	return runs
}

type killWorld struct {
	t          *testing.T
	home       string
	state      *store.Store
	controller *killProcess
	ahead      time.Duration
	runners    []*killRunner
	leaseOf    map[string]string
	// safety: news signals once every helper line, and the controller prints one after each save.
	news  chan struct{}
	ended map[string]bool
}

func newKillWorld(t *testing.T) *killWorld {
	t.Helper()
	w := &killWorld{t: t, home: shortHome(t), news: make(chan struct{}, 1), leaseOf: map[string]string{}, ended: map[string]bool{}}
	for core := range killMachineCores {
		if err := os.WriteFile(filepath.Join(w.home, fmt.Sprintf("core-%d", core)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sock, err := wingd.EnsureSocketPath(w.home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(sock)) })
	w.startController()
	w.state, err = store.OpenExisting(t.Context(), store.DialectSQLite, filepath.Join(w.home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.state.Close() })
	return w
}

func (w *killWorld) startController() {
	w.t.Helper()
	w.controller = startKillProcess(w.t, w.news, "controller", w.home, "controller", "--home", w.home,
		"--cores", fmt.Sprint(killMachineCores), "--ahead", w.ahead.String())
	w.controller.expect("READY", 1, killStepBound)
}

func (w *killWorld) runner(run string, cores int, extra ...string) *killRunner {
	w.t.Helper()
	args := append([]string{"runner", "--home", w.home, "--run", run, "--cores", fmt.Sprint(cores)}, extra...)
	r := &killRunner{killProcess: startKillProcess(w.t, w.news, run, w.home, args...)}
	r.expect("CONNECTED", 1, killStepBound)
	w.runners = append(w.runners, r)
	return r
}

// safety: observe reads the durable ledger and compares it with the processes that really exist.
func (w *killWorld) observe() storedAdmission {
	w.t.Helper()
	var working []*killRunner
	for _, r := range w.runners {
		if r.working() {
			working = append(working, r)
		}
	}
	data, err := w.state.LoadMachineAdmission(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	var state storedAdmission
	if err := json.Unmarshal(data, &state); err != nil {
		w.t.Fatal(err)
	}
	total := 0
	present := map[string]bool{}
	for _, lease := range state.Snapshot.Leases {
		total += lease.MilliCores
		if present[lease.RequestID] {
			w.t.Fatalf("%s holds two leases: %s", lease.RequestID, data)
		}
		if id := w.leaseOf[lease.RequestID]; id != "" && id != lease.ID || w.ended[lease.RequestID] {
			w.t.Fatalf("%s was granted a second time: %s", lease.RequestID, data)
		}
		present[lease.RequestID] = true
		w.leaseOf[lease.RequestID] = lease.ID
	}
	if total > killMachineCores*1000 {
		w.t.Fatalf("%d millicores are held on a machine with %d cores: %s", total, killMachineCores, data)
	}
	for run := range w.leaseOf {
		w.ended[run] = !present[run]
	}
	for _, run := range state.waiting() {
		if present[run] {
			w.t.Fatalf("%s holds and waits: %s", run, data)
		}
		present[run] = true
	}
	for _, ticket := range state.Tickets {
		if ticket.Active {
			if run := ticket.Input.Request.RunID; !present[run] {
				w.t.Fatalf("%s has an active ticket but no lease or place: %s", run, data)
			}
			delete(present, ticket.Input.Request.RunID)
		}
	}
	if len(present) != 0 {
		w.t.Fatalf("ledger entries %v have no active ticket: %s", present, data)
	}
	for _, r := range working {
		if r.working() && !state.holds(r.name) {
			w.t.Fatalf("%s lost its cores while its job still runs: %s", r.name, data)
		}
	}
	for _, r := range w.runners {
		if n, detail := r.said("OVERCOMMITTED"); n != 0 {
			w.t.Fatalf("%s was granted cores that other processes still use: %s", r.name, detail)
		}
		if n, reason := r.said("LOST "); n != 0 {
			w.t.Fatalf("%s is alive and lost its place: %s", r.name, reason)
		}
	}
	return state
}

func (w *killWorld) await(what string, within time.Duration, done func(storedAdmission) bool) time.Duration {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), within)
	defer cancel()
	start := time.Now()
	for !done(w.observe()) {
		select {
		case <-w.news:
		case <-ctx.Done():
			state, _ := json.Marshal(w.observe())
			w.t.Fatalf("%s did not happen within %s: %s", what, within, state)
		}
	}
	return time.Since(start)
}

func (w *killWorld) awaitGrant(r *killRunner, within time.Duration) time.Duration {
	w.t.Helper()
	return w.await(r.name+" being granted", within, func(storedAdmission) bool {
		n, _ := r.said("GRANTED")
		return n == 1
	})
}

// safety: keepsHolding observes for a while that run keeps its lease and next keeps waiting.
func (w *killWorld) keepsHolding(run, next string, during time.Duration) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), during)
	defer cancel()
	for {
		if state := w.observe(); !state.holds(run) || !slices.Equal(state.waiting(), []string{next}) {
			w.t.Fatalf("capacity of %s moved on early: held=%t waiting=%v", run, state.holds(run), state.waiting())
		}
		select {
		case <-w.news:
		case <-ctx.Done():
			return
		}
	}
}

func (w *killWorld) gate(when, step string) {
	w.t.Helper()
	w.controller.send("gate " + when + " victim " + step)
	w.controller.expect("GATED", 1, killStepBound)
}

func (w *killWorld) clock(step time.Duration) {
	w.t.Helper()
	n, _ := w.controller.said("ADVANCED")
	w.ahead += step
	w.controller.send("advance " + step.String())
	w.controller.expect("ADVANCED", n+1, killStepBound)
}

// safety: touch asks about live tickets, as their runners do at every poll, so a jump of the clock is not
// taken for their silence.
func (w *killWorld) touch(runners ...*killRunner) {
	w.t.Helper()
	sock, err := wingd.APISocketPath(w.home)
	if err != nil {
		w.t.Fatal(err)
	}
	api := client.NewAPIClient(sock)
	defer api.CloseIdleConnections()
	for _, ticket := range w.observe().Tickets {
		if !ticket.Active || !slices.ContainsFunc(runners, func(r *killRunner) bool { return r.name == ticket.Input.Request.RunID }) {
			continue
		}
		request, err := http.NewRequestWithContext(w.t.Context(), http.MethodGet,
			client.APIBaseURL+"/api/v1/local/admission/requests/"+ticket.Result.ID, nil)
		if err != nil {
			w.t.Fatal(err)
		}
		response, err := api.Do(request)
		if err != nil {
			w.t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			w.t.Fatalf("ask about %s: %s", ticket.Input.Request.RunID, response.Status)
		}
	}
}

type killCase struct {
	stage string
	// safety: reply is where the controller is stopped inside the save the stage waits for: "before" or
	// "after" it is durable. It is empty for a stage without an unanswered request.
	reply  string
	victim string
}

func (c killCase) name() string {
	parts := []string{c.stage}
	if c.reply != "" {
		parts = append(parts, c.reply+" commit")
	}
	return strings.ReplaceAll(strings.Join(append(parts, c.victim), "/"), " ", "_")
}

var killGateSteps = map[string]string{"request": "requested", "start": "registered", "release": "released"}

// safety: killCases is every reachable pair. A job process exists only from its start to its end, so no
// other stage has a job to kill.
func killCases() []killCase {
	// perf: the two slow cases start first, so the short ones fill the time beside them.
	cases := []killCase{
		{"finished", "", "controller past the release timeout"},
		{"running", "", "job of a silent runner"},
	}
	for _, stage := range []string{"request", "queued", "granted", "start", "running", "finished", "release"} {
		replies := []string{""}
		if killGateSteps[stage] != "" {
			replies = []string{"before", "after"}
		}
		for _, reply := range replies {
			for _, victim := range []string{"runner", "controller", "runner and controller"} {
				cases = append(cases, killCase{stage, reply, victim})
			}
			if stage == "start" || stage == "running" {
				cases = append(cases, killCase{stage, reply, "job"})
			}
		}
	}
	return cases
}

func TestCapacityReturnsAfterAnyKill(t *testing.T) {
	if testing.Short() {
		t.Skip("process test skipped in -short")
	}
	if err := procgroup.Supported(); err != nil {
		t.Skip(err)
	}
	buildFixture(t)
	// safety: a case mostly waits for the controller's one-second sweep, so the cases overlap even
	// where the race lanes run one parallel test at a time.
	slots := make(chan struct{}, killWorkers)
	var cases sync.WaitGroup
	for _, test := range killCases() {
		slots <- struct{}{}
		cases.Go(func() {
			defer func() { <-slots }()
			t.Run(test.name(), func(t *testing.T) { runKillCase(t, test) })
		})
	}
	cases.Wait()
}

func runKillCase(t *testing.T, test killCase) {
	w := newKillWorld(t)
	bystander := w.runner("bystander", 1)
	bystander.advance("request")
	bystander.running()

	var blocker *killRunner
	if test.stage == "queued" {
		blocker = w.runner("blocker", 2)
		blocker.advance("request")
		blocker.running()
	}
	var extra []string
	silent := test.victim == "job of a silent runner"
	if silent {
		extra = []string{"--silent"}
	}
	victim := w.runner("victim", 2, extra...)
	next := w.runner("next", 2)
	queueNext := func() {
		t.Helper()
		next.advance("request")
		next.expect("QUEUED", 1, killStepBound)
	}

	// safety: grants counts the leases the ledger has to have made by the end: one for each run that got its
	// cores, whether or not its runner lived to hear of it.
	grants := 4
	if blocker != nil {
		grants++
	}
	runnerDies := test.victim == "runner" || test.victim == "runner and controller"
	if runnerDies && test.stage == "queued" || test == (killCase{"request", "before", "runner and controller"}) {
		grants--
	}
	if test.reply != "" && test.stage == "request" {
		w.gate(test.reply, "requested")
	}
	victim.advance("request")
	switch test.stage {
	case "request":
	case "queued":
		victim.expect("QUEUED", 1, killStepBound)
		queueNext()
		if waiting := w.observe().waiting(); !slices.Equal(waiting, []string{"victim", "next"}) {
			t.Fatalf("queue before the kill: %v", waiting)
		}
	default:
		victim.expect("GRANTED", 1, killStepBound)
		queueNext()
		switch test.stage {
		case "start":
			w.gate(test.reply, "registered")
			victim.advance("start")
		case "running":
			victim.running()
		case "finished", "release":
			victim.running()
			victim.advance("finish")
			victim.expect("DONE", 1, killStepBound)
			if test.stage == "release" {
				w.gate(test.reply, "released")
				victim.advance("release")
			}
		}
	}
	if test.reply != "" {
		w.controller.expect("HELD", 1, killStepBound)
	}

	var returned time.Duration
	switch test.victim {
	case "runner":
		if test.reply == "" {
			// safety: a stopped controller cannot sweep, so the job is seen outliving its runner.
			if err := w.controller.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
		}
		killRunnerOnly(t, test, victim)
		if test.reply == "" {
			if err := w.controller.cmd.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
		} else {
			w.controller.send("resume")
		}
	case "runner and controller":
		w.controller.kill()
		killRunnerOnly(t, test, victim)
		w.startController()
	case "controller":
		w.controller.kill()
		w.startController()
	case "controller past the release timeout":
		w.controller.kill()
		victim.advance("release")
		victim.expect("RELEASE-LOST", 1, killStepBound)
		w.startController()
	case "job":
		victim.killJob()
		if test.reply != "" {
			w.controller.send("resume")
		}
	}

	switch {
	case silent:
		live := []*killRunner{bystander, next}
		w.touch(live...)
		w.clock(wingd.AdmissionWatchGrace / 2)
		w.touch(live...)
		w.clock(wingd.AdmissionWatchGrace * 2 / 3)
		w.touch(live...)
		w.keepsHolding("victim", "next", killWatchPeriod)
		victim.killJob()
		w.keepsHolding("victim", "next", killWatchPeriod)
		killOnly(t, victim.work)
		returned = w.awaitGrant(next, killReturnBound)
	case test.victim == "controller past the release timeout":
		live := []*killRunner{bystander, next}
		w.touch(live...)
		w.clock(wingd.AdmissionWatchGrace / 2)
		w.touch(live...)
		w.keepsHolding("victim", "next", killWatchPeriod)
		w.clock(wingd.AdmissionWatchGrace * 2 / 3)
		returned = w.awaitGrant(next, killReturnBound)
	case runnerDies:
		if test.stage == "queued" {
			returned = w.await("the dead runner's place coming back", killReturnBound, func(state storedAdmission) bool {
				return slices.Equal(state.waiting(), []string{"next"})
			})
			blocker.complete()
		}
		if test.stage == "request" {
			// safety: a new request makes the controller sweep, so the sweep is seen to come by itself first.
			returned = w.await("the dead runner's cores coming back", killReturnBound, func(state storedAdmission) bool {
				return state.Snapshot.LeaseSeq == grants-2 && !state.holds("victim")
			})
			next.advance("request")
		}
		returned = max(returned, w.awaitGrant(next, killReturnBound))
	default:
		if test.stage == "request" {
			victim.expect("GRANTED", 1, killReturnBound)
			queueNext()
		}
		if test.stage == "queued" {
			if waiting := w.observe().waiting(); !slices.Equal(waiting, []string{"victim", "next"}) {
				t.Fatalf("queue after the restart: %v", waiting)
			}
			blocker.complete()
			w.awaitGrant(victim, killReturnBound)
		}
		if test.stage != "release" {
			w.keepsHolding("victim", "next", 0)
		}
		victim.complete()
		returned = w.awaitGrant(next, killReturnBound)
	}
	t.Logf("capacity returned after %s", returned.Round(time.Millisecond))

	next.complete()
	bystander.complete()
	w.await("every ticket settling", killReturnBound, func(state storedAdmission) bool {
		for _, ticket := range state.Tickets {
			if ticket.Active || ticket.MeasurementPID != 0 {
				return false
			}
		}
		return true
	})
	w.clock(2 * time.Minute)
	last := w.runner("last", killMachineCores)
	last.advance("request")
	w.awaitGrant(last, killReturnBound)
	last.complete()
	w.await("the last job settling", killReturnBound, func(state storedAdmission) bool {
		return !state.holds("last") && len(state.Tickets) == 1 && state.Tickets[0].MeasurementPID == 0
	})
	state := w.observe()
	if len(state.Snapshot.Leases) != 0 || len(state.Snapshot.Waiters) != 0 || state.Tickets[0].Input.Request.RunID != "last" || state.Tickets[0].Active {
		t.Fatalf("left behind: %+v", state)
	}
	if state.Snapshot.LeaseSeq != grants {
		t.Fatalf("the ledger made %d grants, want %d", state.Snapshot.LeaseSeq, grants)
	}
}

// safety: killRunnerOnly checks what the kill leaves: a working job outlives its runner, and one that was not
// registered yet ends by itself.
func killRunnerOnly(t *testing.T, test killCase, victim *killRunner) {
	t.Helper()
	victim.kill()
	switch test.stage {
	case "running":
		if !victim.leader.alive() || !victim.work.alive() {
			t.Fatal("the job did not outlive its runner")
		}
	case "start":
		awaitExit(t, victim.leader)
	}
}

func killOnly(t *testing.T, p osProcess) {
	t.Helper()
	if !p.alive() {
		t.Fatalf("process %d ended before the test killed it", p.pid)
	}
	if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	awaitExit(t, p)
}

func awaitExit(t *testing.T, p osProcess) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), killStepBound)
	defer cancel()
	for p.alive() {
		if ctx.Err() != nil {
			t.Fatalf("process %d did not exit", p.pid)
		}
		runtime.Gosched()
	}
}
