package store

import (
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type retrySource struct {
	tenant *Tenant
	runID  string
	runner capability.Capability
	reads  fakeBlobManifests
}

// safety: a fresh Cloud host writes each result in the scope a retry reads; the last job fails.
func retrySourceFixture(t *testing.T, jobs []nodewire.JobSpec, artifacts bool, shape ...func(*capability.Capability)) retrySource {
	t.Helper()
	tenant, plan, _ := controllerPlanFixture(t, nodewire.PlanDoc{Jobs: jobs})
	return seedRetrySource(t, tenant, plan.RunID, jobs, artifacts, shape...)
}

func seedRetrySource(t *testing.T, tenant *Tenant, run string, jobs []nodewire.JobSpec, artifacts bool, shape ...func(*capability.Capability)) retrySource {
	t.Helper()
	source := retrySource{tenant: tenant, runID: run, reads: fakeBlobManifests{}}
	records := &blobRecords{manifests: source.reads}
	tenant.s.resultRecords = records
	source.runner = authorityRoot("runner", "a")
	source.runner.Grants = []capability.Grant{capability.NodesClaim}
	source.runner.Host = &capability.HostFacts{Kind: capability.HostCloud, Fresh: true}
	for _, apply := range shape {
		apply(&source.runner)
	}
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
		if artifacts {
			member := blob.Member{Team: "a", ManifestDigest: digest('b'), Digest: digest('c'), Path: "artifact", Size: 3}
			source.reads[member.ManifestDigest] = []blob.Member{member}
			commit(member.Digest)
			commit(member.ManifestDigest)
			manifest := blob.ResultRecordKey(intent.Identity.Attempt.Value, "gh:1", authority.Ref.Scope, "p", blob.KindManifest)
			if _, err := tenant.CommitRecord(t.Context(), blob.CommitRecordRequest{Authority: intent.Authority, Source: intent.Identity, Key: manifest, Digest: member.ManifestDigest, Members: []blob.Member{member}}); err != nil {
				t.Fatal(err)
			}
			result.ManifestRecord = &manifest
		}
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
	source := retrySourceFixture(t, []nodewire.JobSpec{{ID: "a"}, {ID: "failed", Needs: []string{"a"}}}, false)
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
