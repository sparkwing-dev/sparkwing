package store

import (
	"errors"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type retrySource struct {
	tenant *Tenant
	runID  string
	runner capability.Capability
	reads  fakeBlobManifests
}

// safety: a fresh Cloud host writes each result in the scope a retry reads; the last job fails.
func retrySourceFixture(t *testing.T, jobs []nodewire.JobSpec) retrySource {
	t.Helper()
	tenant, plan, _ := controllerPlanFixture(t, nodewire.PlanDoc{Jobs: jobs})
	return seedRetrySource(t, tenant, plan.RunID, jobs)
}

func seedRetrySource(t *testing.T, tenant *Tenant, run string, jobs []nodewire.JobSpec) retrySource {
	t.Helper()
	source := retrySource{tenant: tenant, runID: run, reads: fakeBlobManifests{}}
	records := &blobRecords{manifests: source.reads}
	tenant.s.resultRecords = records
	source.runner = authorityRoot("runner", "a")
	source.runner.Grants = []capability.Grant{capability.NodesClaim}
	source.runner.Host = &capability.HostFacts{Kind: capability.HostCloud, Fresh: true}
	authorityPersist(t, tenant.s, source.runner)
	fundUnitClaim(t, tenant.s)
	for index, job := range jobs {
		if job.Approval != nil {
			resolveRetryApproval(t, tenant, run, job.ID, "approved")
			continue
		}
		ref := runspec.NodeRef{RunID: runspec.RunID(run), NodeID: runspec.NodeID(job.ID)}
		claim, err := tenant.s.AsOperator().ClaimUnit(t.Context(), UnitDemand{CapabilityPrefix: source.runner.Prefix, Target: &UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}})
		if err != nil {
			t.Fatalf("claim %s: %v", job.ID, err)
		}
		actor := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix}, CapabilityPrefix: claim.Award.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: ref.RunID, NodeID: ref.NodeID, Holder: claim.Award.Holder, Generation: claim.Award.Generation}}
		admitExecution(t, tenant, actor)
		if _, err := tenant.TransitionNode(t.Context(), StartNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(0)}); err != nil {
			t.Fatal(err)
		}
		if index == len(jobs)-1 {
			if _, err := tenant.TransitionNode(t.Context(), ReportNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(1), Outcome: runstate.NodeFailed}); err != nil {
				t.Fatal(err)
			}
			break
		}
		row, err := tenant.ReadNode(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		intent := blobIntent(actor, runspec.AttemptIdentity{Team: "a", RunID: run, NodeID: job.ID, Attempt: int64(row.Attempt), Generation: int64(row.Generation)})
		intent.Authority.Principal, intent.Identity.Principal = "runner", "runner"
		authority, err := tenant.ResolveBlobAuthority(t.Context(), intent.Authority, capability.DataWrite)
		if err != nil {
			t.Fatal(err)
		}
		digest := func(kind byte) blob.Digest {
			return blob.Digest(strings.Repeat(string("0123456789"[index]), 63) + string(kind))
		}
		commit := func(d blob.Digest) {
			intent.Digest = d
			if _, err := commitTestBlob(t, tenant, intent); err != nil {
				t.Fatal(err)
			}
		}
		result := &runstate.NodeResult{Outcome: runstate.NodeSuccess}
		commit(digest('a'))
		output := blob.ResultRecordKey(intent.Identity.Attempt.Value, "gh:1", authority.Ref.Scope, "p", blob.KindOutput)
		if _, err := tenant.CommitRecord(t.Context(), blob.CommitRecordRequest{Authority: intent.Authority, Source: intent.Identity, Key: output, Digest: digest('a')}); err != nil {
			t.Fatal(err)
		}
		result.OutputRecord = &output
		if _, err := tenant.TransitionNode(t.Context(), ReportNode{Ref: ref, Actor: actor, SourceAttempt: sourceAttempt(row.Attempt), Outcome: runstate.NodeSuccess, Result: result}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	return source
}

func (source retrySource) retry(t *testing.T, mode string) string {
	t.Helper()
	retry, err := source.tenant.AdmitRun(t.Context(), IntakeRequest{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "member"}, IdempotencyKey: "retry-" + mode, RetryMode: mode, Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.runID}}})
	if err != nil {
		t.Fatal(err)
	}
	return retry.RunID
}

func TestSavepointRollbackForgetsLocksTakenAfterIt(t *testing.T) {
	source := retrySourceFixture(t, []nodewire.JobSpec{{ID: "a"}, {ID: "failed", Needs: []string{"a"}}})
	s := source.tenant.s
	if err := s.inTx(t.Context(), func(tx *storeTx) error {
		before := len(tx.workLocks)
		trial, err := savepointTx(t.Context(), tx, "trial")
		if err != nil {
			return err
		}
		if err := lockStateRunTx(t.Context(), tx, "a", source.runID); err != nil {
			return err
		}
		if len(tx.workLocks) != before+1 {
			t.Fatalf("lock was not recorded: %v", tx.workLocks)
		}
		if err := trial.rollback(t.Context(), tx); err != nil {
			return err
		}
		if len(tx.workLocks) != before {
			t.Fatalf("rolled-back lock is still cached: %v", tx.workLocks)
		}
		return trial.release(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func resolveRetryApproval(t *testing.T, tenant *Tenant, runID, job, decision string) {
	t.Helper()
	approver := authorityRoot("approver-"+runID+"-"+job, "a")
	approver.Grants = []capability.Grant{capability.Grant("approvals.write")}
	authorityPersist(t, tenant.s, approver)
	outcome := runstate.NodeSuccess
	if decision == "denied" {
		outcome = runstate.NodeFailed
	}
	_, err := tenant.TransitionNode(t.Context(), nodeTransition{Ref: runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: runspec.NodeID(job)}, To: outcome, Cause: causeApprovalResolve, Actor: runstate.Actor{Kind: runstate.ActorOperator, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: approver.Prefix}}, Extra: transitionExtra{Approval: &runstate.ApprovalResolution{Decision: decision}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestControllerRetryDeniedRunOpensFreshApproval(t *testing.T) {
	tenant, plan, _ := controllerPlanFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "review", Approval: &nodewire.ApprovalSpec{}}, {ID: "job", Needs: []string{"review"}}}})
	records := &blobRecords{manifests: fakeBlobManifests{}}
	tenant.s.resultRecords = records
	resolveRetryApproval(t, tenant, plan.RunID, "review", "denied")
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	source := retrySource{tenant: tenant, runID: plan.RunID}
	runID := source.retry(t, "all")
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	gate, err := tenant.GetApproval(t.Context(), runID, "review")
	if err != nil || gate.ResolvedAt != nil {
		t.Fatalf("denied retry did not regate: %+v %v", gate, err)
	}
}

func TestControllerRetryOfAllJobsRegatesAnApprovedGate(t *testing.T) {
	source := retrySourceFixture(t, []nodewire.JobSpec{{ID: "review", Approval: &nodewire.ApprovalSpec{}}, {ID: "job", Needs: []string{"review"}}, {ID: "failed"}})
	tenant := source.tenant
	runID := source.retry(t, "all")
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	gate, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "review"})
	if err != nil || gate.Status != runstate.StatusApprovalPending {
		t.Fatalf("retry did not open a fresh approval: %+v %v", gate, err)
	}
	narrow := authorityRoot("narrow-"+runID, "a")
	narrow.Grants = []capability.Grant{capability.Grant("runs.write"), capability.Grant("runs.control")}
	authorityPersist(t, tenant.s, narrow)
	if _, err := tenant.TransitionNode(t.Context(), nodeTransition{Ref: gate.Ref, To: runstate.NodeSuccess, Cause: causeApprovalResolve, Actor: runstate.Actor{Kind: runstate.ActorOperator, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: narrow.Prefix}}, Extra: transitionExtra{Approval: &runstate.ApprovalResolution{Decision: "approved"}}}); err == nil {
		t.Fatal("token without approvals.write resolved the retry's approval")
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "job"}
	row, err := tenant.ReadNode(t.Context(), ref)
	if err != nil || row.Status != runstate.StatusPending || row.ReadyAt != nil {
		t.Fatalf("protected job escaped the pending approval: %+v %v", row, err)
	}
	demand := UnitDemand{CapabilityPrefix: source.runner.Prefix, Target: &UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}}
	if _, err := tenant.s.AsOperator().ClaimUnit(t.Context(), demand); err == nil {
		t.Fatal("claimed the protected job without a fresh approval")
	}
	resolveRetryApproval(t, tenant, runID, "review", "approved")
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	row, err = tenant.ReadNode(t.Context(), ref)
	if err != nil || row.Status == runstate.StatusPending && row.ReadyAt == nil {
		t.Fatalf("fresh approval did not release the job: %+v %v", row, err)
	}
}

func TestPartialRetryIsRefusedAtIntakeAndCreatesNoRun(t *testing.T) {
	source := retrySourceFixture(t, []nodewire.JobSpec{{ID: "a"}, {ID: "failed", Needs: []string{"a"}}})
	const want = "retrying only the failed jobs of a run is not available in this version; nothing was retried. Retry all jobs with sparkwing runs retry --all-jobs"
	count := func() (n int) {
		if err := source.tenant.s.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM runs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	for _, mode := range []string{"failed", ""} {
		_, err := source.tenant.AdmitRun(t.Context(), IntakeRequest{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "member"}, IdempotencyKey: "retry-partial" + mode, RetryMode: mode, Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.runID}}})
		var refusal *apierr.Error
		if !errors.As(err, &refusal) || refusal.Code != hosterr.CapabilityUnsupported || refusal.Message != want {
			t.Errorf("mode %q: %v", mode, err)
		}
	}
	if after := count(); after != before {
		t.Fatalf("a refused retry created %d runs", after-before)
	}
}
