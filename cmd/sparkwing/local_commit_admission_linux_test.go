//go:build linux && rewrite_integration

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/gitenv/testgit"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// TestManagedPreCommitGatesTheCommitWhileBackgroundHoldsTheCPUBudget commits
// through an installed pre-commit hook while a normal and a batch run hold the
// whole CPU budget, and holds the check on a FIFO so the commit cannot outrun it.
func TestManagedPreCommitGatesTheCommitWhileBackgroundHoldsTheCPUBudget(t *testing.T) {
	for _, mode := range []string{"classic", "auto"} {
		t.Run(mode, func(t *testing.T) {
			f := newCommitScenario(t, mode)
			passed := f.startCommitWhileBudgetIsHeld(1, true).finish()
			if passed.exit != 0 || !passed.committed || !bytes.Contains(passed.output, []byte("check-passed")) {
				t.Fatalf("passing check under a held budget: exit=%d committed=%t\n%s", passed.exit, passed.committed, passed.output)
			}
			failed := f.startCommitWhileBudgetIsHeld(2, false).finish()
			if failed.exit == 0 || failed.committed || !bytes.Contains(failed.output, []byte("check-failed")) {
				t.Fatalf("failing check did not block the commit: exit=%d committed=%t\n%s", failed.exit, failed.committed, failed.output)
			}
		})
	}
}

var (
	commitScenarioHolders = []string{"background", "nightly"}
	commitHolderPhases    = []string{"heavy", "waiting", "busy", "done"}
)

// safety: the daemon keeps a fifth of its cores in reserve, so the budget and both 0.25-core holders fit
// within 0.8 cores; a cgroup quota of one core cannot then stall the second holder.
const commitScenarioBudget = 0.5

const commitScenarioHolder = `n="$1"; d="$SCENARIO_DIR"; r=$(cat "$d/round")
spin(){ sh -c 'while :; do :; done' & spin=$!; }
halt(){ kill "$spin"; wait "$spin" || true; }
phase(){ echo "$n-$1"; echo "$1" > "$d/$n-$r.$1"; }
spin; phase heavy; read line < "$d/$n.hold"; halt
phase waiting; read line < "$d/$n.hold"
spin; phase busy; read line < "$d/$n.hold"; halt
phase done
`

const commitScenarioCheck = `d="$SCENARIO_DIR"; IFS=: read round verdict < "$d/verdict"
echo started > "$d/check-$round.started"
echo "check-start $round"
read line < "$d/check.hold"
if [ "$verdict" = pass ]; then echo check-passed; exit 0; fi
echo check-failed; exit 1
`

const commitScenarioPipeline = `package main
import("context";sw "github.com/sparkwing-dev/sparkwing/sparkwing")
type pipeline struct{sw.Base; name string}
func(p pipeline) Plan(_ context.Context,plan *sw.Plan,_ sw.NoInputs,_ sw.RunContext)error{
 script:=func(s string)func(context.Context)error{return func(ctx context.Context)error{_,err:=sw.Bash(ctx,s).Run();return err}}
 switch p.name{
 case "precommit":sw.Job(plan,"check",script("sh \"$SCENARIO_DIR/check.sh\""))
 case "background":sw.Job(plan,"build",script("sh \"$SCENARIO_DIR/holder.sh\" background")).Cores(0.25)
 case "nightly":plan.AdmissionClass(sw.AdmissionBatch);sw.Job(plan,"index",script("sh \"$SCENARIO_DIR/holder.sh\" nightly")).Cores(0.25)
 };return nil
}
func main(){for _,name:=range []string{"precommit","background","nightly"}{sw.Register(name,func()sw.Pipeline[sw.NoInputs]{return pipeline{name:name}})};sw.Main()}
`

type commitScenario struct{ *localScenario }

func newCommitScenario(t *testing.T, mode string) commitScenario {
	t.Helper()
	if runtime.NumCPU() < 3 {
		t.Skipf("the local runner here has slots for %d of the 3 runs the scenario holds at once: both background runs and the hook", runtime.NumCPU())
	}
	f := commitScenario{startLocalScenario(t, localScenarioSpec{
		config:    fmt.Sprintf("admission:\n  mode: %s\n  budget: %g,ignore-external\n", mode, commitScenarioBudget),
		pipelines: []string{"precommit", "background", "nightly"},
		preCommit: "precommit",
		source:    commitScenarioPipeline,
		holds:     []string{"background.hold", "nightly.hold", "check.hold"},
	})}
	writeSnapshotFile(t, f.home, "holder.sh", commitScenarioHolder, 0o600)
	writeSnapshotFile(t, f.home, "check.sh", commitScenarioCheck, 0o600)
	f.invoke("pipeline", "hooks", "install")
	t.Setenv("PATH", filepath.Dir(f.cli)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return f
}

type commitObservation struct {
	exit        int
	committed   bool
	output      []byte
	queued      *wingwire.Waiter
	seenRunning string
}

type heldCommit struct {
	f       commitScenario
	round   int
	verdict string
	runs    map[string]string
	stage   map[string]int
	head    string
	output  bytes.Buffer
	exited  chan error
	exitErr error
	done    bool
	obs     commitObservation
}

func (f commitScenario) startCommitWhileBudgetIsHeld(round int, pass bool) *heldCommit {
	t := f.t
	t.Helper()
	c := &heldCommit{f: f, round: round, verdict: "fail", runs: map[string]string{}, stage: map[string]int{}, exited: make(chan error, 1)}
	if pass {
		c.verdict = "pass"
	}
	writeSnapshotFile(t, f.home, "round", fmt.Sprint(round), 0o600)
	for _, holder := range commitScenarioHolders {
		c.runs[holder] = f.submit(holder)
	}
	c.awaitPhase(commitScenarioHolders...)
	if held := f.reservedCores(); held != commitScenarioBudget {
		t.Fatalf("background runs reserve %v cores, want the whole %v-core budget", held, commitScenarioBudget)
	}
	c.advance(commitScenarioHolders...)

	writeSnapshotFile(t, f.home, "verdict", fmt.Sprintf("%d:%s", round, c.verdict), 0o600)
	writeSnapshotFile(t, f.repo, "notes.txt", fmt.Sprintf("round %d\n", round), 0o644)
	runSnapshotGit(t, f.repo, "add", "notes.txt")
	c.head = runSnapshotGit(t, f.repo, "rev-parse", "HEAD")
	ctx, cancel := context.WithCancel(f.ctx)
	commit := testgit.CommandContext(ctx, "git", "-c", "commit.gpgSign=false", "-C", f.repo, "commit", "-q", "-m", fmt.Sprintf("round %d", round))
	commit.Stdout, commit.Stderr = &c.output, &c.output
	// safety: the hook's shell and CLI share git's process group, so one kill reaches all of them on an early
	// failure; WaitDelay bounds the join if a descendant left the group still holding the output pipe.
	commit.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	commit.Cancel = func() error { return syscall.Kill(-commit.Process.Pid, syscall.SIGKILL) }
	commit.WaitDelay = 10 * time.Second
	if err := commit.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { c.exited <- commit.Wait() }()
	t.Cleanup(func() {
		cancel()
		if !c.done {
			c.exitErr, c.done = <-c.exited, true
		}
	})
	awaitLocalRunnerCondition(t, f.ctx, func() bool {
		if c.checkStarted() || c.exitedNow() {
			return true
		}
		for _, waiter := range f.queue().Waiters {
			if waiter.Pipeline == "precommit" {
				c.obs.queued = &waiter
				return true
			}
		}
		return false
	})
	c.notePhase("while both runs sat idle")
	if q := c.obs.queued; q != nil && q.BlockingReason == "" && len(q.WaitingOn) == 0 {
		t.Errorf("queued pre-commit job names no reason for its wait: %+v", *q)
	}
	c.requireHeld("before its check could finish")
	return c
}

func (c *heldCommit) finish() commitObservation {
	f, t := c.f, c.f.t
	t.Helper()
	for _, step := range []struct {
		phase   string
		holders []string
	}{
		{"while both runs were busy", commitScenarioHolders},
		{"after the normal run finished", []string{"background"}},
		{"after both runs finished", []string{"nightly"}},
	} {
		if c.checkStarted() {
			break
		}
		c.advance(step.holders...)
		c.notePhase(step.phase)
	}
	// safety: the unhinted job is charged the whole budget, so only an empty ledger guarantees its admission.
	f.awaitFile(fmt.Sprintf("check-%d.started", c.round))
	c.notePhase("after both runs finished")
	c.requireHeld("while its check was blocked")
	f.release("check.hold")
	awaitLocalRunnerCondition(t, f.ctx, c.exitedNow)
	for _, holder := range commitScenarioHolders {
		for c.stage[holder] < len(commitHolderPhases)-1 {
			c.advance(holder)
		}
	}
	for _, holder := range commitScenarioHolders {
		if got := f.awaitTerminal(c.runs[holder]); got.Status != "success" {
			t.Errorf("%s run did not finish beside the commit: %+v", holder, got)
		}
	}

	var exitStatus *exec.ExitError
	switch {
	case c.exitErr == nil:
	case errors.As(c.exitErr, &exitStatus):
		c.obs.exit = exitStatus.ExitCode()
	default:
		t.Fatalf("git commit: %v\n%s", c.exitErr, c.output.Bytes())
	}
	c.obs.output = c.output.Bytes()
	c.obs.committed = runSnapshotGit(t, f.repo, "rev-parse", "HEAD") != c.head
	waited := "started without queueing"
	if q := c.obs.queued; q != nil {
		waited = fmt.Sprintf("queued as class %q waiting on %v (%s), burst=%t", q.Class, q.WaitingOn, q.BlockingReason, q.Burst)
	}
	t.Logf("round %d %s: hook %s; check first seen running %s; exit %d", c.round, c.verdict, waited, c.obs.seenRunning, c.obs.exit)
	return c.obs
}

// safety: the check cannot finish before finish releases its FIFO, so git waiting with HEAD unchanged holds
// whenever the hook gates the commit, however soon admission starts the job.
func (c *heldCommit) requireHeld(when string) {
	t := c.f.t
	t.Helper()
	if c.exitedNow() {
		started := "before its check started"
		if c.checkStarted() {
			started = "while its check was blocked"
		}
		t.Fatalf("git commit finished %s (%v):\n%s", started, c.exitErr, c.output.Bytes())
	}
	if got := runSnapshotGit(t, c.f.repo, "rev-parse", "HEAD"); got != c.head {
		t.Fatalf("commit %s landed %s", strings.TrimSpace(got), when)
	}
}

func (c *heldCommit) advance(holders ...string) {
	c.f.t.Helper()
	for _, holder := range holders {
		c.f.release(holder + ".hold")
		c.stage[holder]++
	}
	c.awaitPhase(holders...)
}

func (c *heldCommit) awaitPhase(holders ...string) {
	c.f.t.Helper()
	for _, holder := range holders {
		c.f.awaitFile(fmt.Sprintf("%s-%d.%s", holder, c.round, commitHolderPhases[c.stage[holder]]))
	}
}

func (c *heldCommit) notePhase(name string) {
	if c.obs.seenRunning == "" && c.checkStarted() {
		c.obs.seenRunning = name
	}
}

func (c *heldCommit) checkStarted() bool {
	return c.f.exists(fmt.Sprintf("check-%d.started", c.round))
}

func (c *heldCommit) exitedNow() bool {
	if !c.done {
		select {
		case c.exitErr = <-c.exited:
			c.done = true
		default:
		}
	}
	return c.done
}

func (f commitScenario) queue() wingwire.QueueState {
	f.t.Helper()
	state, err := wingdclient.Query(f.ctx, wingdclient.Options{Home: f.home})
	if err != nil {
		f.t.Fatal(err)
	}
	return state
}

func (f commitScenario) reservedCores() float64 {
	f.t.Helper()
	var cores float64
	for _, holder := range f.queue().Holders {
		cores += holder.Resources.Cores
	}
	return cores
}

func (f commitScenario) exists(name string) bool {
	_, err := os.Stat(filepath.Join(f.home, name))
	return err == nil
}
