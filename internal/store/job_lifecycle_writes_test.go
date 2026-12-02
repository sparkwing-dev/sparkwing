package store_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestJobLifecycleWrites(t *testing.T) {
	f := newStoreRecoveryFixtureAt(t, false, storetest.New(t))
	ctx := t.Context()
	exec := func(query string) {
		t.Helper()
		if _, err := f.s.DB().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE job_write_probe (kind TEXT NOT NULL)")
	const resultColumns = "output_record,manifest_record,error,failure_reason,exit_code,failure_json"
	resultTrigger := "CREATE TRIGGER count_result_write AFTER UPDATE OF " + resultColumns + " ON nodes "
	if f.s.Dialect() == store.DialectPostgres {
		exec(`CREATE FUNCTION count_job_write() RETURNS trigger LANGUAGE plpgsql AS $$
   BEGIN INSERT INTO job_write_probe VALUES (TG_ARGV[0]); RETURN NEW; END $$`)
		exec(`CREATE TRIGGER count_event_rewrite AFTER UPDATE ON events FOR EACH ROW
   EXECUTE FUNCTION count_job_write('event')`)
		exec(resultTrigger + "FOR EACH ROW EXECUTE FUNCTION count_job_write('result')")
	} else {
		exec(`CREATE TRIGGER count_event_rewrite AFTER UPDATE ON events
   BEGIN INSERT INTO job_write_probe VALUES ('event'); END`)
		exec(resultTrigger + "BEGIN INSERT INTO job_write_probe VALUES ('result'); END")
	}
	type step struct {
		Applied runstate.Applied
		Node    runstate.NodeRow
		Events  []store.StateEvent
	}
	var trace []step
	record := func(applied runstate.Applied) {
		t.Helper()
		node, err := f.tenant.ReadNode(ctx, f.ref)
		if err != nil {
			t.Fatal(err)
		}
		events, err := f.tenant.ReadStateEvents(ctx, string(f.ref.RunID), 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		trace = append(trace, step{applied, node, events})
	}
	record(runstate.Applied{})
	binding := runstate.CapacityBinding{RunID: string(f.ref.RunID), NodeID: string(f.ref.NodeID), Generation: int64(f.holder.Generation)}
	if got, err := f.tenant.MayStart(ctx, binding, f.holder); err != nil || got.Kind != runstate.AcquireGranted {
		t.Fatalf("capacity: %+v, %v", got, err)
	}
	record(runstate.Applied{})
	started, err := f.tenant.TransitionNode(ctx, store.StartNode{Ref: f.ref, Actor: f.holder, SourceAttempt: acceptanceAttempt(0)})
	if err != nil {
		t.Fatal(err)
	}
	record(started)
	if _, err := f.s.AsOperator().RenewUnit(ctx, f.holder.CapabilityPrefix, true); err != nil {
		t.Fatal(err)
	}
	record(runstate.Applied{})
	result := &runstate.NodeResult{Outcome: runstate.NodeFailed, Reason: "command failed", MaskedError: "exit status 7", ExitCode: new(7)}
	report := store.ReportNode{Ref: f.ref, Actor: f.holder, SourceAttempt: acceptanceAttempt(1), Outcome: result.Outcome, Result: result}
	finished, err := f.tenant.TransitionNode(ctx, report)
	if err != nil {
		t.Fatal(err)
	}
	record(finished)
	replayed, err := f.tenant.TransitionNode(ctx, report)
	if err != nil || !replayed.Replayed {
		t.Fatalf("report replay: %+v, %v", replayed, err)
	}
	record(replayed)
	final, repeated := trace[len(trace)-2], trace[len(trace)-1]
	if !reflect.DeepEqual(final.Node, repeated.Node) || !reflect.DeepEqual(final.Events, repeated.Events) {
		t.Fatal("replaying the completed job changed its state or events")
	}
	if final.Node.Status != runstate.StatusDone || final.Node.Outcome != result.Outcome ||
		final.Node.FailureReason != result.Reason || final.Node.Attempt != 1 || final.Node.StateSeq != started.StateSeq+1 {
		t.Fatalf("terminal job: %+v", final.Node)
	}
	var jobStates []string
	for i, e := range final.Events {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d had sequence %d", i, e.Seq)
		}
		if e.NodeID != string(f.ref.NodeID) || e.StateSeq == 0 {
			continue
		}
		jobStates = append(jobStates, e.Kind)
		if e.StateSeq != int64(len(jobStates)) {
			t.Fatalf("event %s had state sequence %d", e.Kind, e.StateSeq)
		}
	}
	if want := []string{"job_ready", "job_claimed", "job_started", "job_failed"}; !reflect.DeepEqual(jobStates, want) {
		t.Fatalf("job state trace = %v, want %v", jobStates, want)
	}
	if testing.Verbose() {
		epoch := time.Unix(0, 0).UTC()
		normalize := func(p *time.Time) *time.Time {
			if p == nil {
				return nil
			}
			at := epoch.Add(p.Sub(f.now))
			return &at
		}
		for i := range trace {
			n := &trace[i].Node
			n.ReadyAt, n.QueueStartedAt, n.LeaseExpiresAt = normalize(n.ReadyAt), normalize(n.QueueStartedAt), normalize(n.LeaseExpiresAt)
			n.StartedAt, n.FinishedAt, n.CancelRequestedAt = normalize(n.StartedAt), normalize(n.FinishedAt), normalize(n.CancelRequestedAt)
			n.StateDigest = ""
			for j := range trace[i].Events {
				event := &trace[i].Events[j]
				event.At = *normalize(&event.At)
			}
		}
		raw, err := json.Marshal(trace)
		if err != nil {
			t.Fatal(err)
		}
		normalizeIDs := strings.NewReplacer(string(f.ref.RunID), "run", f.owner.CapabilityPrefix, "owner", f.holder.CapabilityPrefix, "holder")
		t.Logf("job lifecycle: %s", normalizeIDs.Replace(string(raw)))
	}
	var resultWrites int
	if err := f.s.DB().QueryRowContext(ctx, "SELECT count(*) FROM job_write_probe WHERE kind='result'").Scan(&resultWrites); err != nil {
		t.Fatal(err)
	}
	if resultWrites != 2 {
		t.Errorf("job result row writes = %d, want one each for start and finish", resultWrites)
	}
	var rewrites int
	if err := f.s.DB().QueryRowContext(ctx, "SELECT count(*) FROM job_write_probe WHERE kind='event'").Scan(&rewrites); err != nil {
		t.Fatal(err)
	}
	if rewrites != 0 {
		t.Errorf("event rows rewritten = %d, want zero", rewrites)
	}
}
