package chaos

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/utils/clock"
	clocktest "k8s.io/utils/clock/testing"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

const (
	actorHelperMode    = "SPARKWING_CHAOS_ACTOR_HELPER"
	actorHelperReadyFD = "SPARKWING_CHAOS_ACTOR_READY_FD"
)

func TestWatchActorHelperProcess(t *testing.T) {
	switch os.Getenv(actorHelperMode) {
	case "descendant":
		ignoreProcessGroupTermination()
		fd, err := strconv.Atoi(os.Getenv(actorHelperReadyFD))
		if err != nil {
			os.Exit(2)
		}
		ready := os.NewFile(uintptr(fd), "actor-helper-ready")
		_, _ = fmt.Fprintln(ready, "ready")
		_ = ready.Close()
		blockActorHelper()
		os.Exit(0)
	case "actor":
		children, err := strconv.Atoi(os.Getenv("SPARKWING_CHAOS_CHILDREN"))
		if err != nil || children < 1 {
			children = 1
		}
		for range children {
			if !startReadyDescendant(true) {
				os.Exit(2)
			}
		}
		fmt.Println("OK sentinel-immediately-before-exit")
		os.Exit(0)
	case "daemon":
		if !startReadyDescendant(false) {
			os.Exit(2)
		}
		os.Exit(0)
	case "hang":
		ignoreProcessGroupTermination()
		blockActorHelper()
		os.Exit(0)
	case "zombie-parent":
		child := exec.Command(os.Args[0], "-test.run=^TestWatchActorHelperProcess$")
		child.Env = append(os.Environ(), actorHelperMode+"=exit")
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if !waitForZombie(child.Process.Pid) {
			os.Exit(2)
		}
		blockActorHelper()
		os.Exit(0)
	case "exit":
		os.Exit(0)
	}
}

func startReadyDescendant(inheritStdout bool) bool {
	reader, writer, err := os.Pipe()
	if err != nil {
		return false
	}
	defer reader.Close()
	child := exec.Command(os.Args[0], "-test.run=^TestWatchActorHelperProcess$")
	child.Env = append(os.Environ(), actorHelperMode+"=descendant", actorHelperReadyFD+"=3")
	child.ExtraFiles = []*os.File{writer}
	if inheritStdout {
		child.Stdout = os.Stdout
	}
	if err := child.Start(); err != nil {
		_ = writer.Close()
		return false
	}
	_ = writer.Close()
	if err := reader.SetReadDeadline(time.Now().Add(3 * time.Second)); err == nil {
		line, err := bufio.NewReader(reader).ReadString('\n')
		if err == nil && line == "ready\n" {
			return true
		}
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	return false
}

func waitForZombie(pid int) bool {
	return pollProcessState(clock.RealClock{}, 3*time.Second, 10*time.Millisecond, func() bool {
		processes, err := procgroup.List()
		if err != nil {
			return false
		}
		for _, process := range processes {
			if process.PID == pid {
				return strings.HasPrefix(process.State, "Z")
			}
		}
		return false
	})
}

func blockActorHelper() {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(2)
	}
	_, _ = listener.Accept()
}

func TestWatchActorReapsExitedProcessAndRecordsFinalOutput(t *testing.T) {
	requireProcessGroups(t)
	h, journal := newProcessHarness(t)
	defer journal.Close()

	cmd := helperCommand("actor", 1)
	stdout, group, err := startActorCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	a := &actor{
		runID:   "exited-parent",
		cmd:     cmd,
		group:   group,
		stdout:  stdout,
		scanned: make(chan struct{}),
	}
	t.Cleanup(func() { _ = h.finishActor(a, true) })
	finished := make(chan struct{})
	go func() { defer close(finished); h.watchActor(a, stdout) }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("exited actor was not reaped while its descendant held stdout open")
	}
	h.mu.Lock()
	exited, granted := a.exited, a.granted
	h.mu.Unlock()
	if !exited || !granted {
		t.Fatalf("reaped actor state: exited=%t granted=%t", exited, granted)
	}
	if cmd.ProcessState == nil || !cmd.ProcessState.Exited() || !group.Reaped() {
		t.Fatal("actor ownership was released before process-group cleanup completed")
	}
}

func TestWatchActorBoundsRepeatedIgnoreTermDescendantChurn(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.2s of real work; the fast class runs under -short")
	}
	requireProcessGroups(t)
	h, journal := newProcessHarness(t)
	defer journal.Close()
	// safety: twenty groups of term-ignoring descendants drain slowly on a loaded box;
	// the per-actor bound catches a hung cleanup, not a slow one.
	h.cfg.Settle = 10 * time.Second
	const actorCount = 20
	var wg sync.WaitGroup
	actors := make([]*actor, 0, actorCount)
	for i := range actorCount {
		cmd := helperCommand("actor", 3)
		stdout, group, err := startActorCommand(cmd)
		if err != nil {
			t.Fatal(err)
		}
		a := &actor{
			runID:   fmt.Sprintf("churn-%d", i),
			cmd:     cmd,
			group:   group,
			stdout:  stdout,
			scanned: make(chan struct{}),
		}
		actors = append(actors, a)
		t.Cleanup(func() { _ = h.finishActor(a, true) })
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.watchActor(a, stdout)
		}()
	}

	wg.Wait()
	for _, a := range actors {
		if !a.group.Reaped() {
			t.Fatalf("process group %d retained ownership after churn", a.group.ID())
		}
	}
}

func TestManagedDaemonBoundsRepeatedIgnoreTermDescendantChurn(t *testing.T) {
	requireProcessGroups(t)
	h := &harness{cfg: config{Settle: time.Second}, t: t, daemons: map[int]*daemonProcess{}}
	const daemonCount = 20
	daemons := make([]*daemonProcess, 0, daemonCount)
	for range daemonCount {
		cmd := helperCommand("daemon", 0)
		if err := h.startDaemonCommand(cmd); err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		daemon := h.daemons[cmd.Process.Pid]
		h.mu.Unlock()
		daemons = append(daemons, daemon)
		t.Cleanup(func() { _ = h.finishDaemon(daemon, true) })
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for _, daemon := range daemons {
		select {
		case <-daemon.done:
		case <-ctx.Done():
			t.Fatalf("managed daemon group %d did not finish cleanup", daemon.group.ID())
		}
	}
	h.mu.Lock()
	remaining := len(h.daemons)
	h.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("%d managed daemon groups remained after cleanup bound", remaining)
	}
	for _, daemon := range daemons {
		if !daemon.group.Reaped() {
			t.Fatalf("daemon process group %d retained ownership after churn", daemon.group.ID())
		}
	}
}

func TestReadStateCancelsAStalledQueueExchange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &harness{cfg: config{OracleTimeout: 25 * time.Millisecond}}
		h.stateReader = func(ctx context.Context) (wingwire.QueueState, error) {
			<-ctx.Done()
			return wingwire.QueueState{}, ctx.Err()
		}
		started := time.Now()
		_, err := h.readState()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("readState error = %v, want deadline exceeded", err)
		}
		if elapsed := time.Since(started); elapsed != h.cfg.OracleTimeout {
			t.Fatalf("stalled queue exchange ran for %s", elapsed)
		}
	})
}

type recordingTB struct {
	testing.TB
	failures []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func TestConvergeFailsWhenTheStateIsNeverReadable(t *testing.T) {
	jr, err := newJournal(filepath.Join(t.TempDir(), "journal"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = jr.Close() })
	unreadable := errors.New("queue state refused")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{{"never readable", unreadable, unreadable.Error()}, {"readable and empty", nil, ""}} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &recordingTB{TB: t}
			h := &harness{t: recorder, jr: jr, timeSource: clocktest.NewFakeClock(time.Unix(1_700_000_000, 0))}
			h.stateReader = func(context.Context) (wingwire.QueueState, error) { return wingwire.QueueState{}, tc.err }
			h.converge()
			if got := strings.Join(recorder.failures, "\n"); (got != "") != (tc.want != "") || !strings.Contains(got, tc.want) {
				t.Errorf("convergence failures = %q, want one naming %q", got, tc.want)
			}
		})
	}
}

func TestProcessGuardRunsWhileQueueStateIsStalled(t *testing.T) {
	requireProcessGroups(t)
	fired := make(chan struct{})
	group, err := procgroup.Start(helperCommand("hang", 0))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		cfg:           config{OracleTimeout: time.Hour, MaxOwnedProcesses: 1},
		guardInterval: 5 * time.Millisecond,
		actors:        map[string]*actor{"guarded": {group: group}},
	}
	h.processReader = func() ([]procgroup.Info, error) {
		return []procgroup.Info{{PID: group.ID(), Group: group.ID()}, {PID: group.ID() + 1, Group: group.ID()}}, nil
	}
	h.processFailure = func([]string) { close(fired) }
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	h.stateReader = func(ctx context.Context) (wingwire.QueueState, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return wingwire.QueueState{}, ctx.Err()
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = group.Terminate(ctx, 20*time.Millisecond)
	}()
	readDone := make(chan struct{})
	go func() {
		_, _ = h.readState()
		close(readDone)
	}()
	defer func() {
		unblock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		select {
		case <-readDone:
		case <-ctx.Done():
			t.Error("queue state did not join after release")
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("queue state did not enter its blocked read")
	}
	stop := h.startProcessGuard()
	defer func() { unblock(); stop() }()
	select {
	case <-fired:
	case <-ctx.Done():
		t.Fatal("process guard was blocked behind QueueState")
	}
	select {
	case <-readDone:
		t.Fatal("queue read completed before the guard ran")
	default:
	}
	unblock()
	select {
	case <-readDone:
	case <-ctx.Done():
		t.Fatal("bounded QueueState did not cancel")
	}
}

func TestActorCleanupFailureRetainsOwnershipForRetry(t *testing.T) {
	requireProcessGroups(t)
	h, journal := newProcessHarness(t)
	defer journal.Close()
	cmd := helperCommand("hang", 0)
	stdout, group, err := startActorCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	a := &actor{runID: "cleanup-retry", cmd: cmd, group: group, stdout: stdout, scanned: make(chan struct{})}
	go func() {
		_, _ = io.Copy(io.Discard, stdout)
		close(a.scanned)
	}()
	probeFailure := errors.New("injected descendant probe failure")
	group.SetDescendantProbe(func(int, bool, bool) (bool, error) { return false, probeFailure })
	err = h.cleanupActor(a)
	if !errors.Is(err, procgroup.ErrCleanup) || !errors.Is(err, probeFailure) {
		t.Fatalf("first cleanup error = %v, want the injected cleanup failure", err)
	}
	if !strings.Contains(err.Error(), "did not exit within cleanup bound") {
		t.Fatalf("process-group cleanup failure was not surfaced: %v", err)
	}
	if group.Reaped() {
		t.Fatal("cleanup failure discarded process-group ownership")
	}
	h.mu.Lock()
	retained := a.cleanupFailed
	h.mu.Unlock()
	if !retained {
		t.Fatal("cleanup failure did not mark the actor for a later retry")
	}
	group.SetDescendantProbe(nil)
	h.cfg.Settle = 2 * time.Second
	if err := h.finishActor(a, true); err != nil {
		t.Fatalf("retry cleanup: %v", err)
	}
	if !group.Reaped() || !a.exited {
		t.Fatal("retry did not reap the retained actor group")
	}
}

func TestDaemonCleanupFailureRetainsLedgerForRetry(t *testing.T) {
	requireProcessGroups(t)
	h := &harness{cfg: config{Settle: time.Second}, t: t, daemons: map[int]*daemonProcess{}}
	group, err := procgroup.Start(helperCommand("hang", 0))
	if err != nil {
		t.Fatal(err)
	}
	daemon := &daemonProcess{group: group, done: make(chan struct{})}
	h.daemons[group.ID()] = daemon
	t.Cleanup(func() {
		group.SetDescendantProbe(nil)
		_ = h.finishDaemon(daemon, true)
	})
	probeFailure := errors.New("injected descendant probe failure")
	group.SetDescendantProbe(func(int, bool, bool) (bool, error) { return false, probeFailure })
	err = h.cleanupDaemon(daemon)
	if !errors.Is(err, procgroup.ErrCleanup) || !errors.Is(err, probeFailure) {
		t.Fatalf("first cleanup error = %v, want the injected cleanup failure", err)
	}
	if group.Reaped() {
		t.Fatal("cleanup failure reaped the daemon ownership anchor")
	}
	if h.daemons[group.ID()] != daemon {
		t.Fatal("cleanup failure deleted the daemon ledger entry")
	}
	if !daemon.cleanupFailed {
		t.Fatal("cleanup failure did not mark the daemon for a later retry")
	}
	group.SetDescendantProbe(nil)
	if err := h.cleanupDaemon(daemon); err != nil {
		t.Fatalf("retry cleanup: %v", err)
	}
	if !group.Reaped() {
		t.Fatal("retry did not reap the retained daemon group")
	}
	if _, ok := h.daemons[group.ID()]; ok {
		t.Fatal("successful cleanup retained the daemon ledger entry")
	}
}

func TestActorCleanupSeparatesOutputDrainFromProcessGroupFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.2s of real work; the fast class runs under -short")
	}
	requireProcessGroups(t)
	h, journal := newProcessHarness(t)
	defer journal.Close()
	h.cfg.Settle = 200 * time.Millisecond
	cmd := helperCommand("exit", 0)
	stdout, group, err := startActorCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdout.Close() }()
	waitForActorLeader(t, group, 10*time.Second)

	a := &actor{runID: "drain-only", cmd: cmd, group: group, stdout: stdout, scanned: make(chan struct{})}
	err = h.cleanupActor(a)
	if !errors.Is(err, errActorDrain) {
		t.Fatalf("cleanup error = %v, want an output-drain failure", err)
	}
	if errors.Is(err, procgroup.ErrCleanup) {
		t.Fatalf("output-drain timeout was reported as a process-group cleanup failure: %v", err)
	}
	if strings.Contains(err.Error(), "did not exit within cleanup bound") {
		t.Fatalf("output-drain timeout claimed the process group did not exit: %v", err)
	}
	if !group.Reaped() {
		t.Fatal("the process group was not reaped before the drain bound elapsed")
	}
}

func TestProcessGuardAcceptsSoakScaleLeaderAnchors(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 2.5s of real work; the fast class runs under -short")
	}
	requireProcessGroups(t)
	h, journal := soakScaleHarness(t)
	defer journal.Close()
	var reported []string
	h.processFailure = func(violations []string) { reported = append(reported, violations...) }

	actors := make([]*actor, 0, h.cfg.MaxActors)
	for i := range h.cfg.MaxActors {
		actors = append(actors, startGuardedActor(t, h, fmt.Sprintf("anchor-%d", i), "actor", 1))
	}
	for _, a := range actors {
		waitForActorLeader(t, a.group, 30*time.Second)
		if a.group.Reaped() {
			t.Fatalf("actor group %d was reaped before the guard sampled it", a.group.ID())
		}
	}

	guard := newProcessGuard(h)
	guard.check()
	if len(reported) > 0 {
		t.Fatalf("guard failed on %d retained ownership anchors: %s", len(actors), strings.Join(reported, "; "))
	}
	if len(guard.since) != len(actors) {
		t.Fatalf("guard tracked %d owned zombies, want %d", len(guard.since), len(actors))
	}
}

func TestProcessGuardAcceptsSoakScaleDescendantZombieBurst(t *testing.T) {
	requireProcessGroups(t)
	h, journal := soakScaleHarness(t)
	defer journal.Close()
	var reported []string
	h.processFailure = func(violations []string) { reported = append(reported, violations...) }

	const burst = 12
	actors := make([]*actor, 0, burst)
	for i := range burst {
		actors = append(actors, startGuardedActor(t, h, fmt.Sprintf("burst-%d", i), "zombie-parent", 0))
	}
	guard := newProcessGuard(h)
	pollProcessState(h.clock(), 30*time.Second, 20*time.Millisecond, func() bool {
		guard.check()
		return len(guard.since) == len(actors)
	})
	if len(guard.since) != len(actors) {
		t.Fatalf("guard saw %d descendant zombies, want %d", len(guard.since), len(actors))
	}
	if len(reported) > 0 {
		t.Fatalf("guard failed on a %d-way descendant zombie burst: %s", burst, strings.Join(reported, "; "))
	}
}

func TestProcessGuardFailsWhenADescendantZombieNeverDrains(t *testing.T) {
	requireProcessGroups(t)
	h, journal := soakScaleHarness(t)
	defer journal.Close()
	h.cfg.MaxZombieDrain = 100 * time.Millisecond
	fired := make(chan []string, 1)
	h.processFailure = func(violations []string) { fired <- violations }

	a := startGuardedActor(t, h, "stalled-descendant", "zombie-parent", 0)
	got := awaitGuardViolation(t, h, 30*time.Second, fired)
	want := fmt.Sprintf("in owned group %d stayed unreaped", a.group.ID())
	if !strings.Contains(got, want) || !strings.Contains(got, "descendant pid ") {
		t.Fatalf("guard reported %q, want a stalled descendant in group %d", got, a.group.ID())
	}
}

func TestProcessGuardFailsWhenALeaderAnchorNeverDrains(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.2s of real work; the fast class runs under -short")
	}
	requireProcessGroups(t)
	h, journal := soakScaleHarness(t)
	defer journal.Close()
	h.cfg.MaxZombieDrain = 100 * time.Millisecond
	fired := make(chan []string, 1)
	h.processFailure = func(violations []string) { fired <- violations }

	a := startGuardedActor(t, h, "stalled-anchor", "actor", 1)
	waitForActorLeader(t, a.group, 30*time.Second)
	got := awaitGuardViolation(t, h, 10*time.Second, fired)
	want := fmt.Sprintf("owned group %d leader anchor", a.group.ID())
	if !strings.Contains(got, want) || !strings.Contains(got, "stayed unreaped") {
		t.Fatalf("guard reported %q, want a stalled anchor for group %d", got, a.group.ID())
	}
}

func TestProcessGuardExemptsZombiesRetainedByAReportedCleanupFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: real process fixture; the fast class runs under -short")
	}
	requireProcessGroups(t)
	h, journal := soakScaleHarness(t)
	defer journal.Close()
	clock := clocktest.NewFakeClock(time.Now())
	h.timeSource = clock
	h.cfg.MaxZombieDrain = 50 * time.Millisecond
	var reported []string
	h.processFailure = func(violations []string) { reported = append(reported, violations...) }

	a := startGuardedActor(t, h, "already-reported", "actor", 1)
	waitForActorLeader(t, a.group, 30*time.Second)
	h.mu.Lock()
	a.cleanupFailed = true
	h.mu.Unlock()

	guard := newProcessGuard(h)
	guard.check()
	clock.Step(time.Second)
	guard.check()
	if len(reported) > 0 {
		t.Fatalf("guard re-reported an already-reported cleanup failure: %s", strings.Join(reported, "; "))
	}
}

func awaitGuardViolation(t *testing.T, h *harness, bound time.Duration, fired <-chan []string) string {
	t.Helper()
	guard := newProcessGuard(h)
	var got string
	if pollProcessState(h.clock(), bound, 20*time.Millisecond, func() bool {
		guard.check()
		select {
		case violations := <-fired:
			got = strings.Join(violations, "; ")
			return true
		default:
			return false
		}
	}) {
		return got
	}
	t.Fatal("process guard reported no violation within its bound")
	return ""
}

func pollProcessState(source clock.Clock, bound, interval time.Duration, predicate func() bool) bool {
	deadline := source.Now().Add(bound)
	for source.Now().Before(deadline) {
		if predicate() {
			return true
		}
		remaining := deadline.Sub(source.Now())
		if remaining <= 0 {
			return false
		}
		source.Sleep(min(interval, remaining))
	}
	return false
}

func waitForActorLeader(t *testing.T, group *procgroup.Group, within time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	select {
	case <-group.LeaderExited():
	case <-ctx.Done():
		t.Fatalf("actor group %d leader did not exit", group.ID())
	}
}

func helperCommand(mode string, children int) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestWatchActorHelperProcess$")
	cmd.Env = append(os.Environ(), actorHelperMode+"="+mode)
	if children > 0 {
		cmd.Env = append(cmd.Env, "SPARKWING_CHAOS_CHILDREN="+strconv.Itoa(children))
	}
	return cmd
}

func newProcessHarness(t *testing.T) (*harness, *journal) {
	journal, err := newJournal(filepath.Join(t.TempDir(), "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return &harness{cfg: config{Settle: time.Second}, t: t, jr: journal}, journal
}

func soakScaleHarness(t *testing.T) (*harness, *journal) {
	t.Helper()
	journal, err := newJournal(filepath.Join(t.TempDir(), "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		cfg:     soakConfig(20260801, 30*time.Minute),
		t:       t,
		jr:      journal,
		actors:  map[string]*actor{},
		daemons: map[int]*daemonProcess{},
	}
	return h, journal
}

func startGuardedActor(t *testing.T, h *harness, runID, mode string, children int) *actor {
	t.Helper()
	cmd := helperCommand(mode, children)
	stdout, group, err := startActorCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	a := &actor{runID: runID, cmd: cmd, group: group, stdout: stdout, scanned: make(chan struct{})}
	go func() {
		_, _ = io.Copy(io.Discard, stdout)
		close(a.scanned)
	}()
	h.mu.Lock()
	h.actors[runID] = a
	h.mu.Unlock()
	t.Cleanup(func() {
		h.mu.Lock()
		a.cleanupFailed = false
		h.mu.Unlock()
		if err := h.finishActor(a, true); err != nil {
			t.Errorf("cleanup actor %s: %v", runID, err)
		}
	})
	return a
}

func requireProcessGroups(t *testing.T) {
	t.Helper()
	if err := procgroup.Supported(); err != nil {
		t.Skip(err)
	}
}

func TestFinishActorAcceptsCompletedDrainAtDeadline(t *testing.T) {
	requireProcessGroups(t)
	h, journal := newProcessHarness(t)
	defer journal.Close()
	group, err := procgroup.Start(helperCommand("exit", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = group.Terminate(context.Background(), 0) })
	<-group.LeaderExited()
	if err := group.Finish(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if !group.Reaped() {
		t.Fatal("fixture group was not reaped")
	}
	t.Logf("owned group %d reaped before actor cases", group.ID())
	h.cfg.Settle = time.Nanosecond
	ctx, cancel := context.WithTimeout(context.Background(), h.processWait())
	defer cancel()
	select {
	case <-ctx.Done():
	default:
		t.Fatal("fixture deadline is not already closed")
	}
	for i := range 32 {
		a := &actor{runID: fmt.Sprintf("completed-%d", i), group: group, stdout: io.NopCloser(strings.NewReader("")), scanned: make(chan struct{})}
		close(a.scanned)
		if err := h.finishActor(a, true); err != nil {
			t.Errorf("case %d completed scanner on reaped group: %v", i, err)
		}
		if !a.exited {
			t.Errorf("case %d completed actor was not marked exited", i)
		}
	}
}
