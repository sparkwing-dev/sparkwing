//go:build linux && rewrite_integration

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	wingdclient "github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/gitenv/testgit"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// TestManagedPreCommitGatesTheCommitWhileBackgroundHoldsTheCPUBudget commits
// through an installed pre-commit hook while a normal and a batch run each hold
// one core of a two-core budget, with no pre-commit history to qualify for a
// burst grant. Each holder moves through a CPU-heavy, an idle and a busy phase
// only when the test writes to its FIFO. The required check decides the commit,
// a wait for admission names its reason, and the background runs finish
// unharmed. The hook's class, wait and starting phase are logged, not asserted.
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

var commitScenarioHolders = []string{"background", "nightly"}

const commitScenarioHolder = `n="$1"; d="$SCENARIO_DIR"; r=$(cat "$d/round")
spin(){ timeout 300 sh -c 'while :; do :; done' & spin=$!; }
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
 case "background":sw.Job(plan,"build",script("sh \"$SCENARIO_DIR/holder.sh\" background")).Cores(1)
 case "nightly":plan.AdmissionClass(sw.AdmissionBatch);sw.Job(plan,"index",script("sh \"$SCENARIO_DIR/holder.sh\" nightly")).Cores(1)
 };return nil
}
func main(){for _,name:=range []string{"precommit","background","nightly"}{sw.Register(name,func()sw.Pipeline[sw.NoInputs]{return pipeline{name:name}})};sw.Main()}
`

type commitScenario struct{ *localScenario }

func newCommitScenario(t *testing.T, mode string) commitScenario {
	t.Helper()
	f := commitScenario{startLocalScenario(t, localScenarioSpec{
		config:    "admission:\n  mode: " + mode + "\n  budget: 2,ignore-external\n",
		pipelines: []string{"precommit", "background", "nightly"},
		preCommit: "precommit",
		source:    commitScenarioPipeline,
		holds:     []string{"background.hold", "nightly.hold"},
	})}
	writeSnapshotFile(t, f.home, "holder.sh", commitScenarioHolder, 0o600)
	writeSnapshotFile(t, f.home, "check.sh", commitScenarioCheck, 0o600)
	f.invoke("pipeline", "hooks", "install")
	t.Setenv("PATH", filepath.Dir(f.cli)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return f
}

type commitObservation struct {
	exit          int
	committed     bool
	output        []byte
	queued        *wingwire.Waiter
	startedDuring string
}

type heldCommit struct {
	f       commitScenario
	round   int
	verdict string
	runs    map[string]string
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
	c := &heldCommit{f: f, round: round, verdict: "fail", runs: map[string]string{}, exited: make(chan error, 1)}
	if pass {
		c.verdict = "pass"
	}
	writeSnapshotFile(t, f.home, "round", fmt.Sprint(round), 0o600)
	for _, holder := range commitScenarioHolders {
		c.runs[holder] = f.submit(holder)
	}
	f.advanceHolders(round, "heavy")
	if held := f.reservedCores(); held != 2 {
		t.Fatalf("background runs reserve %v cores, want the whole two-core budget", held)
	}
	for _, holder := range commitScenarioHolders {
		f.release(holder + ".hold")
	}
	f.advanceHolders(round, "waiting")

	writeSnapshotFile(t, f.home, "verdict", fmt.Sprintf("%d:%s", round, c.verdict), 0o600)
	writeSnapshotFile(t, f.repo, "notes.txt", fmt.Sprintf("round %d\n", round), 0o644)
	runSnapshotGit(t, f.repo, "add", "notes.txt")
	c.head = runSnapshotGit(t, f.repo, "rev-parse", "HEAD")
	commit := testgit.CommandContext(f.ctx, "git", "-c", "commit.gpgSign=false", "-C", f.repo, "commit", "-q", "-m", fmt.Sprintf("round %d", round))
	commit.Stdout, commit.Stderr = &c.output, &c.output
	if err := commit.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { c.exited <- commit.Wait() }()
	// safety: return with both reservations still held, so a caller can judge the hook against a full budget.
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
	if c.obs.queued != nil {
		if c.obs.queued.BlockingReason == "" && len(c.obs.queued.WaitingOn) == 0 {
			t.Errorf("queued pre-commit job names no reason for its wait: %+v", *c.obs.queued)
		}
		if got := runSnapshotGit(t, f.repo, "rev-parse", "HEAD"); got != c.head {
			t.Errorf("commit %s landed while its check was still queued", strings.TrimSpace(got))
		}
	}
	return c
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

func (c *heldCommit) finish() commitObservation {
	f, t := c.f, c.f.t
	t.Helper()
	phase := func(name string) {
		if c.obs.startedDuring == "" && c.checkStarted() {
			c.obs.startedDuring = name
		}
	}
	phase("waiting")
	for _, holder := range commitScenarioHolders {
		f.release(holder + ".hold")
	}
	f.advanceHolders(c.round, "busy")
	phase("busy")
	f.release("background.hold")
	f.awaitFile(fmt.Sprintf("background-%d.done", c.round))
	awaitLocalRunnerCondition(t, f.ctx, c.exitedNow)
	phase("after a background release")
	f.release("nightly.hold")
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
	if !c.obs.committed && c.obs.startedDuring == "" {
		t.Errorf("commit was refused without running its check:\n%s", c.obs.output)
	}
	waited := "started without queueing"
	if q := c.obs.queued; q != nil {
		waited = fmt.Sprintf("queued as class %q waiting on %v (%s), burst=%t", q.Class, q.WaitingOn, q.BlockingReason, q.Burst)
	}
	t.Logf("round %d %s: hook %s; check started during %s; exit %d", c.round, c.verdict, waited, c.obs.startedDuring, c.obs.exit)
	return c.obs
}

func (f commitScenario) advanceHolders(round int, phase string) {
	f.t.Helper()
	for _, holder := range commitScenarioHolders {
		f.awaitFile(fmt.Sprintf("%s-%d.%s", holder, round, phase))
	}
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
