package store

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestOpenFailsAQueuedRetryOfOnlyTheFailedJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	cipher := fixtureSecretCipher(t)
	s.runEnvCipher, s.auditDigests = cipher, cipher
	jobs := []nodewire.JobSpec{{ID: "a"}, {ID: "failed", Needs: []string{"a"}}}
	tenant, plan, _ := planFixtureWithInput(t, runspec.DispatchController, nil, s)
	if plan.Seal.Plan, err = json.Marshal(testBodyPlan(nodewire.PlanDoc{Jobs: jobs})); err != nil {
		t.Fatal(err)
	}
	if plan.Seal.Resolved.Settings, err = settings.ResolvePlan(settings.PlanInputs{Declarations: runspec.CheckoutDeclarations{Version: 1}, Request: plan.Seal.Request, Plan: testBodyPlan(nodewire.PlanDoc{Jobs: jobs})}); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.AcceptPlan(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	source := seedRetrySource(t, tenant, plan.RunID, jobs)
	partial, whole := source.retry(t, "all"), ""
	if _, err := s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	queuedRetry, err := tenant.AdmitRun(t.Context(), IntakeRequest{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "member"}, IdempotencyKey: "retry-queued", RetryMode: "all", Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.runID}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{partial, queuedRetry.RunID} {
		s.testOnlyExec(t, `UPDATE runs SET lineage_json=CAST(json_set(CAST(lineage_json AS TEXT),'$.retry',json('{"mode":"failed","results":{}}')) AS BLOB) WHERE team='a' AND id=?`, run)
	}
	again, err := tenant.AdmitRun(t.Context(), IntakeRequest{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "member"}, IdempotencyKey: "retry-whole", RetryMode: "all", Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.runID}}})
	if err != nil {
		t.Fatal(err)
	}
	whole = again.RunID
	s.testOnlyExec(t, `UPDATE runs SET lineage_json=CAST(json_set(CAST(lineage_json AS TEXT),'$.retry',json('{"mode":"all","results":{}}')) AS BLOB) WHERE team='a' AND id=?`, whole)
	before, err := tenant.GetRun(t.Context(), whole)
	if err != nil {
		t.Fatal(err)
	}
	for run, want := range map[string]runstate.RunState{partial: runstate.RunRunning, queuedRetry.RunID: runstate.RunPending} {
		got, err := tenant.GetRun(t.Context(), run)
		if err != nil || got.Status != string(want) {
			t.Fatalf("saved retry %s is %q before the open, want %s: %v", run, got.Status, want, err)
		}
	}

	reopened, err := Open(t.Context(), path, WithPolicies(func(*Store) (Policies, error) { return Policies{RunEnvironment: cipher}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	for _, run := range []string{partial, queuedRetry.RunID} {
		got, err := tenant.GetRun(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != string(runstate.RunFailed) || got.Error != "retrying only the failed jobs of a run is not available in this version; this run was stopped. Retry all jobs with sparkwing runs retry --all-jobs" {
			t.Fatalf("saved retry %s of the failed jobs is %q with error %q", run, got.Status, got.Error)
		}
		nodes, err := tenant.ListNodes(t.Context(), run)
		if err != nil || len(nodes) != len(jobs) {
			t.Fatalf("retry %s has %d jobs, want %d: %v", run, len(nodes), len(jobs), err)
		}
		for _, node := range nodes {
			if node.Status != "done" || node.Outcome != "cancelled" {
				t.Errorf("job %s of refused retry %s is %s/%s, so it can still run", node.NodeID, run, node.Status, node.Outcome)
			}
		}
	}
	after, err := tenant.GetRun(t.Context(), whole)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status {
		t.Fatalf("a retry of all jobs went from %q to %q", before.Status, after.Status)
	}
}

func TestOpenStopsARetryOfOnlyTheFailedJobsWithAClaimedJob(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, source, run := savedPartialRetry(t, path, []nodewire.JobSpec{{ID: "job"}, {ID: "other", Needs: []string{"job"}}})
	tenant := source.tenant
	claimed := runspec.NodeRef{RunID: runspec.RunID(run), NodeID: "job"}
	claim, err := tenant.s.AsOperator().ClaimUnit(t.Context(), UnitDemand{CapabilityPrefix: source.runner.Prefix, Target: &UnitRef{Kind: capability.UnitNode, RunID: claimed.RunID, NodeID: claimed.NodeID}})
	if err != nil {
		t.Fatal(err)
	}
	actor := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix}, CapabilityPrefix: claim.Award.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: claimed.RunID, NodeID: claimed.NodeID, Holder: claim.Award.Holder, Generation: claim.Award.Generation}}
	admitExecution(t, tenant, actor)
	if _, err := tenant.TransitionNode(t.Context(), StartNode{Ref: claimed, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(t.Context(), path, WithPolicies(func(*Store) (Policies, error) { return Policies{RunEnvironment: s.runEnvCipher}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	got, err := tenant.GetRun(t.Context(), run)
	if err != nil || got.Status != string(runstate.RunRunning) {
		t.Fatalf("a run with a claimed job is %q: %v", got.Status, err)
	}
	row, err := tenant.ReadNode(t.Context(), claimed)
	if err != nil || row.Status != runstate.StatusRunning || row.CancelRequestedAt == nil {
		t.Fatalf("claimed job was not asked to stop: %+v %v", row, err)
	}
	other, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(run), NodeID: "other"})
	if err != nil || other.Outcome != runstate.NodeCancelled {
		t.Fatalf("unclaimed job can still run: %+v %v", other, err)
	}
	if _, err := tenant.TransitionNode(t.Context(), nodeTransition{Ref: claimed, Actor: actor, To: runstate.NodeCancelled, Cause: runstate.CauseReport, SourceAttempt: sourceAttempt(1), Extra: transitionExtra{Result: &runstate.NodeResult{Outcome: runstate.NodeCancelled}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	got, err = tenant.GetRun(t.Context(), run)
	if err != nil || got.FinishedAt == nil || got.Status != string(runstate.RunFailed) || got.Error != "" {
		t.Fatalf("run ended %q with error %q after its claim drained: %v", got.Status, got.Error, err)
	}
}

func TestOpenRefusesWhenASavedRetryCannotBeFailed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, _, run := savedPartialRetry(t, path, []nodewire.JobSpec{{ID: "job"}})
	s.testOnlyExec(t, `UPDATE runs SET state_actor=? WHERE team='a' AND id=?`, []byte("{"), run)

	reopened, err := Open(t.Context(), path, WithPolicies(func(*Store) (Policies, error) { return Policies{RunEnvironment: s.runEnvCipher}, nil }))
	if err == nil {
		_ = reopened.Close()
		t.Fatal("opened a store whose saved retry could not be failed")
	}
	if !strings.Contains(err.Error(), "fail saved retry "+run+" of only the failed jobs: ") || !strings.Contains(err.Error(), "; the store was not opened") || strings.Contains(err.Error(), "runs cancel") {
		t.Fatalf("error lacks the run or the outcome, or advises a cancel that cannot read it: %v", err)
	}
}

func savedPartialRetry(t *testing.T, path string, jobs []nodewire.JobSpec) (*Store, retrySource, string) {
	t.Helper()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	cipher := fixtureSecretCipher(t)
	s.runEnvCipher, s.auditDigests = cipher, cipher
	tenant, plan, _ := planFixtureWithInput(t, runspec.DispatchController, nil, s)
	if plan.Seal.Plan, err = json.Marshal(testBodyPlan(nodewire.PlanDoc{Jobs: jobs})); err != nil {
		t.Fatal(err)
	}
	if plan.Seal.Resolved.Settings, err = settings.ResolvePlan(settings.PlanInputs{Declarations: runspec.CheckoutDeclarations{Version: 1}, Request: plan.Seal.Request, Plan: testBodyPlan(nodewire.PlanDoc{Jobs: jobs})}); err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.AcceptPlan(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	source := seedRetrySource(t, tenant, plan.RunID, jobs)
	run := source.retry(t, "all")
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, `UPDATE runs SET lineage_json=CAST(json_set(CAST(lineage_json AS TEXT),'$.retry',json('{"mode":"failed","results":{}}')) AS BLOB) WHERE team='a' AND id=?`, run)
	return s, source, run
}

func TestOpenRefusesWhenASavedRetryCannotBeRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, _, run := savedPartialRetry(t, path, []nodewire.JobSpec{{ID: "job"}})
	s.testOnlyExec(t, `UPDATE runs SET lineage_json=? WHERE team='a' AND id=?`, []byte("{"), run)

	reopened, err := Open(t.Context(), path, WithPolicies(func(*Store) (Policies, error) { return Policies{RunEnvironment: s.runEnvCipher}, nil }))
	if err == nil {
		_ = reopened.Close()
		t.Fatal("opened a store with an unfinished retry it could not read")
	}
	if !strings.Contains(err.Error(), "read unfinished retries: decode lineage of run "+run+": ") || !strings.Contains(err.Error(), "; the store was not opened") || strings.Contains(err.Error(), "runs cancel") {
		t.Fatalf("error lacks the run or the outcome, or advises a cancel that cannot read it: %v", err)
	}
}
