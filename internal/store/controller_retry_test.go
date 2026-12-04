package store

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestControllerRetryReusesSuccessfulJobWithoutAnAttempt(t *testing.T) {
	for _, missing := range []string{"", "records", "run", "node"} {
		t.Run("missing="+missing, func(t *testing.T) {
			tenant, plan, _ := controllerPlanFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job"}, {ID: "next", Needs: []string{"job"}}}})
			s := tenant.s
			records := &blobRecords{manifests: fakeBlobManifests{}}
			s.resultRecords, s.materializations = records, records
			// safety: a fresh host writes the shared scope the retry reads its reused output from.
			actor := controllerJobActor(t, tenant, plan.RunID, func(c *capability.Capability) {
				c.Host = &capability.HostFacts{Kind: capability.HostCloud, Fresh: true}
			})
			startNext := func(run string) runstate.Actor {
				claim, err := s.AsOperator().ClaimUnit(t.Context(), UnitDemand{CapabilityPrefix: "runner", Target: &UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(run), NodeID: "next"}})
				if err != nil {
					t.Fatal(err)
				}
				reader := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix}, CapabilityPrefix: claim.Award.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: runspec.RunID(run), NodeID: "next", Holder: claim.Award.Holder, Generation: claim.Award.Generation}}
				admitExecution(t, tenant, reader)
				if _, err := tenant.TransitionNode(t.Context(), StartNode{Ref: runspec.NodeRef{RunID: runspec.RunID(run), NodeID: "next"}, Actor: reader, SourceAttempt: sourceAttempt(0)}); err != nil {
					t.Fatal(err)
				}
				return reader
			}
			pre, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(plan.RunID), NodeID: "job"})
			if err != nil {
				t.Fatal(err)
			}
			intent := blobIntent(actor, runspec.AttemptIdentity{Team: "a", RunID: plan.RunID, NodeID: "job", Attempt: int64(pre.Attempt), Generation: int64(pre.Generation)})
			intent.Authority.Principal, intent.Identity.Principal = "runner", "runner"
			if _, err := commitTestBlob(t, tenant, intent); err != nil {
				t.Fatal(err)
			}
			authority, err := tenant.ResolveBlobAuthority(t.Context(), intent.Authority, capability.DataWrite)
			if err != nil {
				t.Fatal(err)
			}
			output := blob.ResultRecordKey(intent.Identity.Attempt.Value, "gh:1", authority.Ref.Scope, "p", blob.KindOutput)
			if _, err := tenant.CommitRecord(t.Context(), blob.CommitRecordRequest{Authority: intent.Authority, Source: intent.Identity, Key: output, Digest: intent.Digest}); err != nil {
				t.Fatal(err)
			}
			if _, err := tenant.TransitionNode(t.Context(), ReportNode{Ref: pre.Ref, Actor: actor, SourceAttempt: sourceAttempt(pre.Attempt), Outcome: runstate.NodeSuccess, Result: &runstate.NodeResult{Outcome: runstate.NodeSuccess, OutputRecord: &output}}); err != nil {
				t.Fatal(err)
			}
			failed := startNext(plan.RunID)
			if _, err := tenant.TransitionNode(t.Context(), ReportNode{Ref: runspec.NodeRef{RunID: runspec.RunID(plan.RunID), NodeID: "next"}, Actor: failed, SourceAttempt: sourceAttempt(1), Outcome: runstate.NodeFailed}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
				t.Fatal(err)
			}
			retry, err := tenant.AdmitRun(t.Context(), IntakeRequest{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "member"}, IdempotencyKey: "retry", RetryMode: "failed", Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: plan.RunID}}})
			if err != nil {
				t.Fatal(err)
			}
			switch missing {
			case "records":
				rewriteSchemaExec(t, s.db, `DELETE FROM blob_records WHERE team='a' AND run_id=?`, plan.RunID)
			case "run":
				rewriteSchemaExec(t, s.db, `DELETE FROM runs WHERE team='a' AND id=?`, plan.RunID)
			case "node":
				rewriteSchemaExec(t, s.db, `DELETE FROM nodes WHERE team='a' AND run_id=? AND node_id='job'`, plan.RunID)
			}
			run := mustReadRun(t, tenant, retry.RunID)
			if run.Retry == nil || run.Retry.Results["job"].Ref != pre.Ref {
				t.Fatalf("retry lost its reuse selection: %+v", run.Retry)
			}
			for range 2 {
				if _, err := s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
					t.Fatal(err)
				}
			}
			reused, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(retry.RunID), NodeID: "job"})
			if missing != "" {
				if err != nil || reused.Status != runstate.StatusPending || reused.ReadyAt == nil || reused.OutputRecord != nil {
					t.Fatalf("missing source did not fall back to execution: %+v, %v", reused, err)
				}
				if _, err := s.AsOperator().ClaimUnit(t.Context(), UnitDemand{CapabilityPrefix: "runner", Target: &UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(retry.RunID), NodeID: "job"}}); err != nil {
					t.Fatalf("missing source job cannot execute: %v", err)
				}
				return
			}
			if err != nil || reused.Status != runstate.StatusDone || reused.Outcome != runstate.NodeSuccess || reused.Attempt != 0 || reused.OutputRecord == nil {
				t.Fatalf("reused job must finish with output and zero attempts: %+v, %v", reused, err)
			}
			var attempts int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM node_attempts WHERE team='a' AND run_id=? AND node_id='job'`, retry.RunID).Scan(&attempts); err != nil || attempts != 0 {
				t.Fatalf("reused job attempts=%d: %v", attempts, err)
			}
			if _, err := s.AsOperator().ClaimUnit(t.Context(), UnitDemand{CapabilityPrefix: "runner", Target: &UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(retry.RunID), NodeID: "job"}}); err == nil {
				t.Fatalf("reused job remained claimable: %v", err)
			}
			rewriteSchemaExec(t, s.db, `DELETE FROM runs WHERE team='a' AND id=?`, plan.RunID)
			reader := startNext(retry.RunID)
			hit, err := tenant.LookupRecord(t.Context(), blob.RecordLookup{Authority: blob.Authority{CapabilityRef: reader.CapabilityPrefix}, Key: *reused.OutputRecord})
			if err != nil || !hit.Found || hit.Record.Digest != intent.Digest {
				t.Fatalf("dependent cannot read reused output: %+v, %v", hit, err)
			}
		})
	}
}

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
	tenant.s.resultRecords, tenant.s.materializations = records, records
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

// Each reused level adds a deferred read round, so reuse that waits for its
// dependencies must still finish a chain longer than the store's read retries.
func TestControllerRetryReusesAChainOfStoredResults(t *testing.T) {
	chain := []nodewire.JobSpec{{ID: "a"}, {ID: "b", Needs: []string{"a"}}, {ID: "c", Needs: []string{"b"}}, {ID: "d", Needs: []string{"c"}}, {ID: "failed", Needs: []string{"d"}}}
	pair := []nodewire.JobSpec{{ID: "a"}, {ID: "b", Needs: []string{"a"}}, {ID: "failed", Needs: []string{"b"}}}
	for name, shape := range map[string]struct {
		jobs      []nodewire.JobSpec
		artifacts bool
	}{"four outputs": {chain, false}, "two artifact manifests": {pair, true}} {
		t.Run(name, func(t *testing.T) {
			source := retrySourceFixture(t, shape.jobs, shape.artifacts)
			runID := source.retry(t, "failed")
			if _, err := source.tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
				t.Fatal(err)
			}
			for _, job := range shape.jobs {
				row, err := source.tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: runspec.NodeID(job.ID)})
				if err != nil {
					t.Fatal(err)
				}
				if job.ID == "failed" {
					if row.Status != runstate.StatusPending || row.ReadyAt == nil {
						t.Fatalf("failed job was not released after its reused dependencies: %+v", row)
					}
					continue
				}
				if row.Status != runstate.StatusDone || row.Outcome != runstate.NodeSuccess || row.Attempt != 0 || row.OutputRecord == nil || shape.artifacts && row.ManifestRecord == nil {
					t.Fatalf("job %s was not reused: %+v", job.ID, row)
				}
			}
		})
	}
}

// A refused source must not stop the controller sweep, which would hold every
// run after it, so the job runs again instead.
func TestControllerRetryRunsARefusedReuseAgainAndKeepsSweeping(t *testing.T) {
	source := retrySourceFixture(t, []nodewire.JobSpec{{ID: "a"}, {ID: "failed", Needs: []string{"a"}}}, false)
	refused := source.retry(t, "failed")
	other := source.retry(t, "all")
	rewriteSchemaExec(t, source.tenant.s.db, `UPDATE nodes SET spec_hash='changed' WHERE team='a' AND run_id=? AND node_id='a'`, source.runID)
	if _, err := source.tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatalf("a refused reuse stopped the sweep: %v", err)
	}
	for _, runID := range []string{refused, other} {
		run := mustReadRun(t, source.tenant, runID)
		row, err := source.tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "a"})
		if err != nil || run.State != runstate.RunRunning || row.Status != runstate.StatusPending || row.ReadyAt == nil || row.OutputRecord != nil {
			t.Fatalf("run %s did not advance to execution: %s %+v %v", runID, run.State, row, err)
		}
	}
}

type failingResultBytes struct {
	fakeBlobManifests
	err error
}

func (f failingResultBytes) VerifyBlob(context.Context, blob.Blob) error { return f.err }

// A temporary failure is not a verdict on the source: running the job again would
// repeat a successful job's work and side effects, so the sweep retries instead.
func TestControllerRetryWaitsOutATransientReuseFailure(t *testing.T) {
	for name, cause := range map[string]error{
		"unavailable reader":        authorityError(hosterr.Unavailable, "result reader is restarting"),
		"refusal past its deadline": errors.Join(authorityError(hosterr.IllegalTransition, "refused"), context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			source := retrySourceFixture(t, []nodewire.JobSpec{{ID: "a"}, {ID: "failed", Needs: []string{"a"}}}, false)
			runID := source.retry(t, "failed")
			s := source.tenant.s
			healthy := s.materializations
			failing := &blobRecords{manifests: failingResultBytes{source.reads, cause}}
			s.resultRecords, s.materializations = failing, failing
			if _, err := s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err == nil {
				t.Fatal("a transient reuse failure was treated as a verdict")
			}
			ref := runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "a"}
			if row, err := source.tenant.ReadNode(t.Context(), ref); err != nil || row.Status != runstate.StatusPending || row.ReadyAt != nil {
				t.Fatalf("job was released to run again during a transient failure: %+v %v", row, err)
			}
			s.materializations = healthy
			if _, err := s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
				t.Fatal(err)
			}
			if row, err := source.tenant.ReadNode(t.Context(), ref); err != nil || row.Status != runstate.StatusDone || row.Attempt != 0 {
				t.Fatalf("job was not reused once the failure passed: %+v %v", row, err)
			}
		})
	}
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

func TestControllerRetryRegatesWhenAnyDependentRunsAgain(t *testing.T) {
	for _, miss := range []string{"none", "leaf records", "host scope", "all", "nested gates", "joining gates", "failed descendant", "changed descendant"} {
		t.Run(miss, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			jobs := []nodewire.JobSpec{{ID: "review", Approval: &nodewire.ApprovalSpec{}}, {ID: "job", Needs: []string{"review"}}, {ID: "leaf", Needs: []string{"job"}}, {ID: "failed"}}
			if miss == "nested gates" {
				jobs = append(jobs[:1], append([]nodewire.JobSpec{{ID: "second-review", Approval: &nodewire.ApprovalSpec{}, Needs: []string{"review"}}}, jobs[1:]...)...)
				jobs[2].Needs = []string{"second-review"}
			}
			if miss == "joining gates" {
				jobs = append(jobs[:1], append([]nodewire.JobSpec{{ID: "second-review", Approval: &nodewire.ApprovalSpec{}}}, jobs[1:]...)...)
				jobs[2].Needs = []string{"review", "second-review"}
			}
			if miss == "failed descendant" {
				jobs[len(jobs)-1].Needs = []string{"leaf"}
			}
			source := retrySourceFixture(t, jobs, false, func(c *capability.Capability) {
				if miss == "host scope" {
					c.Host = &capability.HostFacts{Kind: capability.HostSelfHosted, CacheScope: "host-0123456789abcdef", MachineID: "runner"}
				}
			})
			mode := "failed"
			if miss == "all" {
				mode = "all"
			}
			runID := source.retry(t, mode)
			if miss == "leaf records" {
				rewriteSchemaExec(t, source.tenant.s.db, `DELETE FROM blob_records WHERE run_id=? AND node_id='leaf'`, source.runID)
			}
			if miss == "changed descendant" {
				rewriteSchemaExec(t, source.tenant.s.db, `UPDATE nodes SET spec_hash='changed' WHERE run_id=? AND node_id='leaf'`, source.runID)
			}
			for range 2 {
				if _, err := source.tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
					t.Fatal(err)
				}
			}
			gate, err := source.tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "review"})
			if err != nil {
				t.Fatal(err)
			}
			if miss == "none" || miss == "nested gates" || miss == "joining gates" {
				if gate.Status != runstate.StatusDone {
					t.Fatalf("fully reused gate: %+v", gate)
				}
				if miss == "nested gates" || miss == "joining gates" {
					second, err := source.tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "second-review"})
					if err != nil || second.Status != runstate.StatusDone || second.Attempt != 0 {
						t.Fatalf("second gate not reused: %+v %v", second, err)
					}
				}
				for _, id := range []string{"job", "leaf"} {
					row, err := source.tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: runspec.NodeID(id)})
					if err != nil || row.Status != runstate.StatusDone || row.Attempt != 0 || row.OutputRecord == nil {
						t.Fatalf("dependent not reused: %+v %v", row, err)
					}
				}
				return
			}
			if miss == "host scope" && (!strings.Contains(logs.String(), "record scope is not readable") || !strings.Contains(logs.String(), source.runID) || !strings.Contains(logs.String(), runID)) {
				t.Fatalf("scope reuse miss has no diagnostic: %s", &logs)
			}
			narrow := authorityRoot("narrow-"+runID, "a")
			narrow.Grants = []capability.Grant{capability.Grant("runs.write"), capability.Grant("runs.control")}
			authorityPersist(t, source.tenant.s, narrow)
			if _, err := source.tenant.TransitionNode(t.Context(), nodeTransition{Ref: gate.Ref, To: runstate.NodeSuccess, Cause: causeApprovalResolve, Actor: runstate.Actor{Kind: runstate.ActorOperator, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: narrow.Prefix}}, Extra: transitionExtra{Approval: &runstate.ApprovalResolution{Decision: "approved"}}}); err == nil {
				t.Fatal("token without approvals.write resolved retry approval")
			}
			if gate.Status != runstate.StatusApprovalPending {
				t.Fatalf("retry must open a fresh approval: %+v", gate)
			}
			ref := runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "job"}
			row, err := source.tenant.ReadNode(t.Context(), ref)
			if err != nil || row.Status != runstate.StatusPending || row.ReadyAt != nil || row.Attempt != 0 || row.OutputRecord != nil {
				t.Fatalf("protected work escaped pending gate: %+v %v", row, err)
			}
			if _, err := source.tenant.s.AsOperator().ClaimUnit(t.Context(), UnitDemand{CapabilityPrefix: source.runner.Prefix, Target: &UnitRef{Kind: capability.UnitNode, RunID: ref.RunID, NodeID: ref.NodeID}}); err == nil {
				t.Fatal("claimed protected work without fresh approval")
			}
			resolveRetryApproval(t, source.tenant, runID, "review", "approved")
			if _, err := source.tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
				t.Fatal(err)
			}
			row, err = source.tenant.ReadNode(t.Context(), ref)
			if err != nil || row.Status == runstate.StatusPending && row.ReadyAt == nil {
				t.Fatalf("fresh approval did not release work: %+v %v", row, err)
			}
		})
	}
}

func TestControllerRetryDeniedRunOpensFreshApproval(t *testing.T) {
	tenant, plan, _ := controllerPlanFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "review", Approval: &nodewire.ApprovalSpec{}}, {ID: "job", Needs: []string{"review"}}}})
	records := &blobRecords{manifests: fakeBlobManifests{}}
	tenant.s.materializations, tenant.s.resultRecords = records, records
	resolveRetryApproval(t, tenant, plan.RunID, "review", "denied")
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	source := retrySource{tenant: tenant, runID: plan.RunID}
	runID := source.retry(t, "failed")
	if _, err := tenant.s.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
		t.Fatal(err)
	}
	gate, err := tenant.GetApproval(t.Context(), runID, "review")
	if err != nil || gate.ResolvedAt != nil {
		t.Fatalf("denied retry did not regate: %+v %v", gate, err)
	}
}

func TestRetryGateMaterializesLongGroupWithoutControllerPrefetch(t *testing.T) {
	jobs := []nodewire.JobSpec{{ID: "review", Approval: &nodewire.ApprovalSpec{}}, {ID: "a", Needs: []string{"review"}}, {ID: "b", Needs: []string{"a"}}, {ID: "c", Needs: []string{"b"}}, {ID: "d", Needs: []string{"c"}}, {ID: "failed"}}
	source := retrySourceFixture(t, jobs, false)
	runID := source.retry(t, "failed")
	run := mustReadRun(t, source.tenant, runID)
	selected := run.Retry.Results["review"]
	_, err := source.tenant.TransitionNode(t.Context(), materializeNode{Ref: runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "review"}, Actor: controllerActor(runID), Materialize: &runstate.MaterializeSource{Kind: runstate.SourceManualRetry, Result: &selected}})
	if err != nil {
		t.Fatalf("materializing a gate exhausted the deferred-read budget: %v", err)
	}
	for _, id := range []string{"review", "a", "b", "c", "d"} {
		row, err := source.tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: runspec.NodeID(id)})
		if err != nil || row.Status != runstate.StatusDone || row.Attempt != 0 || id != "review" && row.OutputRecord == nil {
			t.Fatalf("group member not reused: %+v %v", row, err)
		}
	}
}
