package sessionledger

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrphanedSessionEventOmitsCommandArguments(t *testing.T) {
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), &fakeProbe{})
	record(t, l, "run-orphan", "build", 4242)
	records, err := l.List()
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v, err = %v", records, err)
	}
	// Records written before command text was removed can still be swept.
	const secret = "orphan-secret-argument"
	data, err := os.ReadFile(records[0].filename())
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	if err := json.Unmarshal(data, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy["command"] = "tool " + secret
	legacy["program"] = "tool-" + secret
	data, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(records[0].filename(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	outcomes, err := l.Sweep(t.Context(), SweepOptions{})
	if err != nil || len(outcomes) != 1 || outcomes[0].Verdict != verdictReaped {
		t.Fatalf("outcomes = %+v, err = %v", outcomes, err)
	}
	events := &eventRecorder{}
	if errs := RecordOutcomes(t.Context(), events, "doctor", outcomes); len(errs) != 0 {
		t.Fatal(errs)
	}
	if len(events.payloads) != 1 || strings.Contains(events.payloads[0], secret) {
		t.Fatalf("events = %q, want one event without command arguments", events.payloads)
	}
}

type fakeProbe struct {
	alive      map[int]bool
	terminated []Handle
	failKill   error
}

func (f *fakeProbe) OwnerAlive(rec Record) (bool, error) { return f.alive[rec.OwnerPID], nil }

func (f *fakeProbe) Terminate(_ context.Context, h Handle) error {
	if f.failKill != nil {
		return f.failKill
	}
	f.terminated = append(f.terminated, h)
	return nil
}

func record(t *testing.T, l *Ledger, run, node string, owner int) func() {
	t.Helper()
	release, err := l.Record(Record{
		Run: run, Node: node, OwnerPID: owner, OwnerBirth: "b",
		Handle:      Handle{Kind: "session", LeaderPID: owner + 100, SessionID: owner + 100, LeaderBirth: "lb"},
		Description: "go",
	})
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func TestRecordIsListedUntilReleased(t *testing.T) {
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), &fakeProbe{})
	release := record(t, l, "run-1", "build", 4242)
	got, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Run != "run-1" || got[0].Node != "build" || got[0].Handle.LeaderPID != 4342 {
		t.Fatalf("records = %+v", got)
	}
	release()
	got, err = l.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("released record still listed: %+v", got)
	}
}

func TestRecordRefusesWhatItCannotSweep(t *testing.T) {
	l := OpenWithProbe(t.TempDir(), &fakeProbe{})
	if _, err := l.Record(Record{Run: "r", Node: "n", OwnerPID: 1}); err == nil {
		t.Fatal("recorded init as an owner")
	}
	if _, err := l.Record(Record{Run: "", Node: "n", OwnerPID: 5}); err == nil {
		t.Fatal("recorded a session with no run")
	}
}

func TestListReportsAFileItCannotUseBesideTheRecords(t *testing.T) {
	for name, body := range map[string]string{"not json": "{not json", "no run": "{}"} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "sessions")
			l := OpenWithProbe(dir, &fakeProbe{})
			record(t, l, "run-1", "build", 4242)
			damaged := filepath.Join(dir, "run-1", "build", "4242-4343.json")
			if err := os.WriteFile(damaged, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			got, err := l.List()

			if len(got) != 1 {
				t.Errorf("records = %+v, want the one real record", got)
			}
			if err == nil || !strings.Contains(err.Error(), damaged) || !strings.Contains(err.Error(), "repair that path, or clean up what it tracks and delete it") {
				t.Errorf("List = %v, want %s reported with what to do", err, damaged)
			}
		})
	}
}

func TestSweepEndsOnlySessionsWhoseOwnerIsGone(t *testing.T) {
	probe := &fakeProbe{alive: map[int]bool{1000: true}}
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), probe)
	record(t, l, "run-live", "build", 1000)
	record(t, l, "run-dead", "build", 2000)
	record(t, l, "run-dead", "test", 2001)

	out, err := l.Sweep(context.Background(), SweepOptions{})
	if err != nil {
		t.Fatal(err)
	}
	verdicts := map[string]Verdict{}
	for _, o := range out {
		verdicts[o.Run+"/"+o.Node] = o.Verdict
	}
	want := map[string]Verdict{"run-live/build": VerdictLive, "run-dead/build": verdictReaped, "run-dead/test": verdictReaped}
	for k, v := range want {
		if verdicts[k] != v {
			t.Errorf("%s = %s, want %s", k, verdicts[k], v)
		}
	}
	if len(probe.terminated) != 2 {
		t.Fatalf("terminated %d handles, want 2", len(probe.terminated))
	}
	left, _ := l.List()
	if len(left) != 1 || left[0].Run != "run-live" {
		t.Fatalf("records after sweep = %+v, want only the live one", left)
	}
}

func TestSweepScopedToARunLeavesOtherRunsAlone(t *testing.T) {
	probe := &fakeProbe{}
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), probe)
	record(t, l, "run-a", "build", 2000)
	record(t, l, "run-b", "build", 2001)
	out, err := l.Sweep(context.Background(), SweepOptions{Run: "run-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Run != "run-a" || out[0].Verdict != verdictReaped {
		t.Fatalf("outcomes = %+v", out)
	}
	left, _ := l.List()
	if len(left) != 1 || left[0].Run != "run-b" {
		t.Fatalf("records after scoped sweep = %+v", left)
	}
}

func TestDryRunReportsWithoutKillingOrRemoving(t *testing.T) {
	probe := &fakeProbe{}
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), probe)
	record(t, l, "run-dead", "build", 2000)
	out, err := l.Sweep(context.Background(), SweepOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Verdict != VerdictWouldReap {
		t.Fatalf("outcomes = %+v", out)
	}
	if len(probe.terminated) != 0 {
		t.Fatal("dry run terminated a session")
	}
	if left, _ := l.List(); len(left) != 1 {
		t.Fatal("dry run removed the record")
	}
}

func TestSweepKeepsARecordItCouldNotEnd(t *testing.T) {
	probe := &fakeProbe{failKill: errors.New("stuck in D state")}
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), probe)
	record(t, l, "run-dead", "build", 2000)
	out, err := l.Sweep(context.Background(), SweepOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Verdict != verdictFailed || out[0].Err == nil {
		t.Fatalf("outcomes = %+v", out)
	}
	if left, _ := l.List(); len(left) != 1 {
		t.Fatal("a session that could not be ended lost its record")
	}
}

func TestSweepOfAMissingLedgerIsEmpty(t *testing.T) {
	l := OpenWithProbe(filepath.Join(t.TempDir(), "never-created"), &fakeProbe{})
	out, err := l.Sweep(context.Background(), SweepOptions{})
	if err != nil || len(out) != 0 {
		t.Fatalf("sweep = %+v, %v", out, err)
	}
}

// OpenWithProbe returns the ledger at dir with a caller-supplied probe.
func OpenWithProbe(dir string, probe probe) *Ledger { return &Ledger{dir: dir, probe: probe} }

func TestSweepChecksLivenessOfSelectedOwners(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SPARKWING_HOME", t.TempDir())
	probe := &fakeProbe{alive: map[int]bool{1000: true}}
	ledger := OpenWithProbe(t.TempDir(), probe)
	record(t, ledger, "run", "job", 1000)
	outcomes, err := ledger.Sweep(t.Context(), SweepOptions{StoppedOwner: func(int, string) bool { return true }})
	if err != nil || len(outcomes) != 1 || outcomes[0].Verdict != VerdictLive || len(probe.terminated) != 0 {
		t.Fatalf("selected live owner was not spared: outcomes=%+v terminated=%+v err=%v", outcomes, probe.terminated, err)
	}
}

type recordKeepingProbe struct {
	fakeProbe
	path string
}

func (p *recordKeepingProbe) Terminate(context.Context, Handle) error {
	return errors.Join(os.Remove(p.path), os.MkdirAll(filepath.Join(p.path, "held"), 0o700))
}

func TestSweepReportsASettledRecordItCannotRemove(t *testing.T) {
	probe := &recordKeepingProbe{}
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), probe)
	record(t, l, "run-1", "build", 1000)
	records, err := l.List()
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v, %v", records, err)
	}
	probe.path = records[0].filename()

	outcomes, err := l.Sweep(t.Context(), SweepOptions{})

	if err != nil || len(outcomes) != 1 {
		t.Fatalf("outcomes = %+v, %v", outcomes, err)
	}
	if outcomes[0].Err == nil || !strings.Contains(outcomes[0].Err.Error(), probe.path) {
		t.Fatalf("outcome error = %v, want the kept record %s reported", outcomes[0].Err, probe.path)
	}
}

func TestSweepReportsAnOrdinaryFailureWithoutBlamingTheRecord(t *testing.T) {
	denied := errors.New("operation not permitted")
	l := OpenWithProbe(filepath.Join(t.TempDir(), "sessions"), &fakeProbe{failKill: denied})
	record(t, l, "run-1", "build", 1000)

	out, err := l.Sweep(t.Context(), SweepOptions{})
	if err != nil || len(out) != 1 || out[0].Err == nil || out[0].Err.Error() != denied.Error() {
		t.Fatalf("Sweep = %+v, %v, want the failure without advice about the record", out, err)
	}
}

func TestSweepNamesTheRecordWhoseHandleItCannotEnd(t *testing.T) {
	for name, handle := range map[string]Handle{
		"no kind":            {LeaderPID: 4242, SessionID: 4242, LeaderBirth: "lb"},
		"unknown kind":       {Kind: "container", LeaderPID: 4242},
		"job without a name": {Kind: "job", LeaderPID: 4242},
	} {
		t.Run(name, func(t *testing.T) {
			l := Open(filepath.Join(t.TempDir(), "sessions"))
			if _, err := l.Record(Record{Run: "run-1", Node: "build", OwnerPID: os.Getpid(), OwnerBirth: "an-earlier-incarnation", Handle: handle}); err != nil {
				t.Fatal(err)
			}
			records, err := l.List()
			if err != nil || len(records) != 1 {
				t.Fatalf("records = %+v, %v", records, err)
			}

			out, err := l.Sweep(t.Context(), SweepOptions{})

			if err != nil || len(out) != 1 || out[0].Err == nil {
				t.Fatalf("Sweep = %+v, %v, want the record refused", out, err)
			}
			for _, want := range []string{records[0].filename(), "repair that path, or clean up what it tracks and delete it"} {
				if !strings.Contains(out[0].Err.Error(), want) {
					t.Errorf("outcome error = %v, want %q in it", out[0].Err, want)
				}
			}
			if _, err := os.Stat(records[0].filename()); err != nil {
				t.Errorf("the refused record is gone: %v", err)
			}
		})
	}
}
