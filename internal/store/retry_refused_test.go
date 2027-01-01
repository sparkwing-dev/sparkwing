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

// TestOpenFailsAQueuedRetryOfOnlyTheFailedJobs states that an unfinished retry saved as rerunning only the
// failed jobs runs nothing and says why, while a retry of all jobs is left alone.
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
	source := seedRetrySource(t, tenant, plan.RunID, jobs, false)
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
		if got.Status != string(runstate.RunFailed) || !strings.Contains(got.Error, "retrying only the failed jobs of a run is not available in this version") {
			t.Fatalf("saved retry %s of the failed jobs is %q with error %q", run, got.Status, got.Error)
		}
		nodes, err := tenant.ListNodes(t.Context(), run)
		if err != nil {
			t.Fatal(err)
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
