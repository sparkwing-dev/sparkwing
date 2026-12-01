package store

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type selfClaimFixture struct {
	tenant   *Tenant
	owner    runstate.Actor
	operator runstate.Actor
	ref      runspec.NodeRef
	claim    runstate.ReconciledNode
	intake   IntakeRequest
	root     capability.Capability
}

func newSelfClaimFixture(t *testing.T, s *Store, request string) selfClaimFixture {
	t.Helper()
	var stores []*Store
	if s != nil {
		stores = append(stores, s)
	}
	tenant, in, _ := intakeFixture(t, stores...)
	s = tenant.s
	root := authorityRoot("local-owner", "a")
	root.Subject.Kind = capability.SubjectLocal
	root.Grants = []capability.Grant{capability.RunsWrite, capability.RunsControl, capability.NodesClaim, capability.TriggersClaim}
	authorityPersist(t, s, root)
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	in.Authority = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	in.Request.Origin = runspec.OriginLocal
	in.Request.Git.Repository.Key = "git:example.com/repo"
	in.Request.RequestedArgs = map[string]string{"request": request}
	return admitSelfClaim(t, tenant, in, root)
}

func admitSelfClaim(t *testing.T, tenant *Tenant, in IntakeRequest, root capability.Capability) selfClaimFixture {
	t.Helper()
	ctx, s := t.Context(), tenant.s
	admitted, err := tenant.AdmitRun(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	award, err := s.AsOperator().ClaimUnit(ctx, UnitDemand{CapabilityPrefix: root.Prefix, Target: &UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(admitted.RunID)}})
	if err != nil {
		t.Fatal(err)
	}
	owner := runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: award.Award.CapabilityPrefix}, CapabilityPrefix: award.Award.CapabilityPrefix, Owner: award.Owner}
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}}}}
	declarations := runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion}
	resolved, err := settings.ResolvePlan(settings.PlanInputs{Request: admitted.Request, Declarations: declarations, Plan: plan, Context: settings.Context{Local: true}})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.AcceptPlan(ctx, PlanAcceptance{RunID: admitted.RunID, Actor: owner, Seal: runspec.SealInput{Request: admitted.Request, Declarations: declarations, Plan: body, Resolved: runspec.Resolved{Args: admitted.Request.Request.RequestedArgs, SecretArgs: []string{}, Settings: resolved, Guards: runspec.Guards{Passed: true}}}}); err != nil {
		t.Fatal(err)
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(admitted.RunID), NodeID: "job"}
	claim, err := tenant.ReconcileNode(ctx, ReconcileRequest{Ref: ref, Actor: owner, Policy: runstate.SourceNone})
	if err != nil || claim.Kind != runstate.Execute || claim.Claim == nil {
		t.Fatalf("self claim: %+v, %v", claim, err)
	}
	operator := runstate.Actor{Kind: runstate.ActorOperator, Authority: in.Authority}
	return selfClaimFixture{tenant: tenant, owner: owner, operator: operator, ref: ref, claim: claim, intake: in, root: root}
}

func (f selfClaimFixture) cancelRun(t *testing.T) {
	t.Helper()
	if _, err := f.tenant.TransitionRun(t.Context(), runstate.RunTransition{RunID: f.ref.RunID, Actor: f.operator, To: runstate.RunCancelled, Cause: runstate.RunCancel}); err != nil {
		t.Fatal(err)
	}
}

func (f selfClaimFixture) ownerCancel(t *testing.T, actor runstate.Actor) (runstate.Applied, error) {
	t.Helper()
	return f.tenant.TransitionNode(t.Context(), CancelNode{Ref: f.ref, Actor: actor, Result: &runstate.NodeResult{Outcome: runstate.NodeCancelled}})
}

func (f selfClaimFixture) jobCancelAudits(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.tenant.s.queryRow(t.Context(), `SELECT COUNT(*) FROM audit_events WHERE team='a' AND run_id=? AND kind='job.cancel_requested'`, string(f.ref.RunID)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f selfClaimFixture) holder() runstate.Actor {
	c := f.claim.Claim
	return runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: c.CapabilityPrefix}, CapabilityPrefix: c.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: f.ref.RunID, NodeID: f.ref.NodeID, Holder: c.Holder, Generation: c.Generation}}
}

func (f selfClaimFixture) requireStillClaimed(t *testing.T, applied runstate.Applied, err error, status runstate.NodeStatus) {
	t.Helper()
	if err != nil || !applied.CancelRequested {
		t.Fatalf("owner cancel = %+v, %v; want a cancellation request only", applied, err)
	}
	row, err := f.tenant.ReadNode(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != status || row.Outcome != "" || row.ClaimedBy == "" || row.CapabilityPrefix != f.claim.Claim.CapabilityPrefix {
		t.Fatalf("refused cancel changed the claim: %+v", row)
	}
}

// SelfClaimCancellation runs the self-claim cancellation cases against a store from open.
func SelfClaimCancellation(t *testing.T, open func(*testing.T) *Store) {
	t.Run("own unstarted self-claim of a cancelled run settles", func(t *testing.T) {
		f := newSelfClaimFixture(t, open(t), "allowed")
		f.cancelRun(t)
		audits := f.jobCancelAudits(t)
		applied, err := f.ownerCancel(t, f.owner)
		if err != nil || applied.CancelRequested {
			t.Fatalf("owner cancel = %+v, %v; want a committed cancellation", applied, err)
		}
		row, err := f.tenant.ReadNode(t.Context(), f.ref)
		if err != nil || row.Status != runstate.StatusDone || row.Outcome != runstate.NodeCancelled || row.ClaimedBy != "" || row.CapabilityPrefix != "" || row.OwnerCapabilityPrefix != "" {
			t.Fatalf("settled self-claim = %+v, %v; want cancelled and released", row, err)
		}
		if got := f.jobCancelAudits(t); got != audits+1 {
			t.Fatalf("job cancellation audit records = %d, want %d", got, audits+1)
		}
		events, err := f.tenant.ReadStateEvents(t.Context(), string(f.ref.RunID), 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		cancelled := 0
		for _, event := range events {
			if event.NodeID == string(f.ref.NodeID) && event.Kind == "job_cancelled" && event.StateSeq == row.StateSeq {
				cancelled++
			}
		}
		if cancelled != 1 {
			t.Fatalf("job_cancelled events for the settled claim = %d, want 1: %+v", cancelled, events)
		}
		if _, err := f.tenant.TransitionNode(t.Context(), ReportNode{Ref: f.ref, Actor: f.holder(), Outcome: runstate.NodeSuccess, SourceAttempt: sourceAttempt(0)}); err == nil {
			t.Fatal("the released holder reported after the owner settled its claim")
		}
	})
	t.Run("cancellation not requested stays a request", func(t *testing.T) {
		f := newSelfClaimFixture(t, open(t), "unrequested")
		applied, err := f.ownerCancel(t, f.owner)
		f.requireStillClaimed(t, applied, err, runstate.StatusPending)
	})
	t.Run("started attempt stays a request", func(t *testing.T) {
		f := newSelfClaimFixture(t, open(t), "started")
		holder := f.holder()
		permission, err := f.tenant.MayStart(t.Context(), runstate.CapacityBinding{RunID: string(f.ref.RunID), NodeID: string(f.ref.NodeID), Generation: int64(f.claim.Claim.Generation)}, holder)
		if err != nil || permission.Kind != runstate.AcquireGranted {
			t.Fatalf("admit: %+v, %v", permission, err)
		}
		if _, err := f.tenant.TransitionNode(t.Context(), StartNode{Ref: f.ref, Actor: holder, SourceAttempt: sourceAttempt(0)}); err != nil {
			t.Fatal(err)
		}
		f.cancelRun(t)
		applied, err := f.ownerCancel(t, f.owner)
		f.requireStillClaimed(t, applied, err, runstate.StatusRunning)
	})
	for _, refused := range []struct {
		name, column string
		value        any
	}{
		{"an expired claim stays a request for the reaper", "lease_expires_at", int64(1)},
		{"a node with an earlier started attempt stays a request", "attempt", "1"},
		{"a claim held by another executor stays a request", "claimed_by", "another-runner"},
		{"a claim the owner did not self-claim stays a request", "owner_capability_prefix", ""},
		{"a previous owner's self-claim stays a request", "owner_capability_prefix", "previous-owner"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			f := newSelfClaimFixture(t, open(t), refused.name)
			f.tenant.s.testOnlyExec(t, `UPDATE nodes SET `+refused.column+`=? WHERE team='a' AND run_id=? AND node_id=?`, refused.value, f.ref.RunID, f.ref.NodeID)
			f.cancelRun(t)
			applied, err := f.ownerCancel(t, f.owner)
			f.requireStillClaimed(t, applied, err, runstate.StatusPending)
		})
	}
	t.Run("another run's host is refused", func(t *testing.T) {
		f := newSelfClaimFixture(t, open(t), "target")
		in := f.intake
		in.Request.RequestedArgs = map[string]string{"request": "other"}
		other := admitSelfClaim(t, f.tenant, in, f.root)
		f.cancelRun(t)
		var refusal *ErrIllegalTransition
		if _, err := f.ownerCancel(t, other.owner); err == nil || errors.As(err, &refusal) && refusal.Reason == ReasonTerminal {
			t.Fatalf("another run's host cancelled this run's claim: %v", err)
		}
		row, err := f.tenant.ReadNode(t.Context(), f.ref)
		if err != nil || row.Status != runstate.StatusPending || row.ClaimedBy == "" {
			t.Fatalf("refused cancel changed the claim: %+v, %v", row, err)
		}
	})
}

func TestSelfClaimCancellation(t *testing.T) {
	SelfClaimCancellation(t, func(*testing.T) *Store { return nil })
}
