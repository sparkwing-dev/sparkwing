package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func acceptLocalOwnerPlan(t *testing.T, plan nodewire.PlanDoc, stores ...*Store) (*Tenant, AdmissionResult, runstate.Actor) {
	t.Helper()
	ctx := t.Context()
	tenant, in, _ := intakeFixture(t, stores...)
	s := tenant.s
	root := authorityRoot("local-owner", "a")
	root.Subject.Kind = capability.SubjectLocal
	root.Grants = []capability.Grant{capability.RunsWrite, capability.NodesClaim, capability.TriggersClaim}
	authorityPersist(t, s, root)
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	in.Authority = capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: root.Prefix}
	in.Request.Origin = runspec.OriginLocal
	in.Request.Git.Repository.Key = "git:example.com/repo"
	admitted, err := tenant.AdmitRun(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	award, err := s.AsOperator().ClaimUnit(ctx, UnitDemand{CapabilityPrefix: root.Prefix, Target: &UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(admitted.RunID)}})
	if err != nil {
		t.Fatal(err)
	}
	actor := runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: award.Award.CapabilityPrefix}, CapabilityPrefix: award.Award.CapabilityPrefix, Owner: award.Owner}
	declarations := runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion}
	resolved, err := settings.ResolvePlan(settings.PlanInputs{Request: admitted.Request, Declarations: declarations, Plan: plan, Context: settings.Context{Local: true}})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tenant.AcceptPlan(ctx, PlanAcceptance{RunID: admitted.RunID, Actor: actor, Seal: runspec.SealInput{Request: admitted.Request, Declarations: declarations, Plan: body, Resolved: runspec.Resolved{Args: map[string]string{"message": "hello"}, SecretArgs: []string{}, Settings: resolved, Guards: runspec.Guards{Passed: true}}}})
	if err != nil {
		t.Fatal(err)
	}
	return tenant, admitted, actor
}

func TestLocalAcceptedPlanReconcilesIndependentJobAwards(t *testing.T) {
	ctx := t.Context()
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "first", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}}, {ID: "second", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}, Needs: []string{"first"}}}}
	tenant, admitted, actor := acceptLocalOwnerPlan(t, plan)
	snapshot, err := tenant.ReadOwnerSnapshot(ctx, actor.Authority, admitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range snapshot.Nodes {
		if row.OwnerExecution == nil || !row.OwnerExecution.Allowed {
			t.Fatalf("job %s unavailable to owner: %+v", row.Ref.NodeID, row.OwnerExecution)
		}
	}
	var first string
	for _, id := range []runspec.NodeID{"first", "second"} {
		ref := runspec.NodeRef{RunID: runspec.RunID(admitted.RunID), NodeID: id}
		result, err := tenant.ReconcileNode(ctx, ReconcileRequest{Ref: ref, Actor: actor, Policy: runstate.SourceNone})
		if err != nil || result.Kind != runstate.Execute || result.Claim == nil {
			t.Fatalf("claim %s: kind=%v err=%v", id, result.Kind, err)
		}
		if first == result.Claim.CapabilityPrefix {
			t.Fatal("jobs reused capability")
		}
		first = result.Claim.CapabilityPrefix
		holder := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: first}, CapabilityPrefix: first, NodeFence: runspec.NodeFence{RunID: ref.RunID, NodeID: ref.NodeID, Holder: result.Claim.Holder, Generation: result.Claim.Generation}}
		permission, err := tenant.MayStart(ctx, runstate.CapacityBinding{RunID: admitted.RunID, NodeID: string(id), Generation: int64(result.Claim.Generation)}, holder)
		if err != nil || permission.Kind != runstate.AcquireGranted {
			t.Fatalf("admit %s: %+v %v", id, permission, err)
		}
		if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: holder, SourceAttempt: sourceAttempt(0)}); err != nil {
			t.Fatal(err)
		}
		if _, err := tenant.TransitionNode(ctx, ReportNode{Ref: ref, Actor: holder, Outcome: runstate.NodeSuccess, SourceAttempt: sourceAttempt(1)}); err != nil {
			t.Fatal(err)
		}
		if _, err := tenant.ReadOwnerSnapshot(ctx, actor.Authority, admitted.RunID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOwnerWaitsForOccupiedConcurrencyGroup(t *testing.T) {
	OwnerGroupWait(t, nil)
	t.Run("expired", func(t *testing.T) { testOwnerGroupWait(t, "box", time.Millisecond, true, nil) })
}

// OwnerGroupWait checks full and held owner reads against the actual claim transaction.
func OwnerGroupWait(t *testing.T, open func(*testing.T) *Store) {
	t.Helper()
	for _, scope := range []string{"run", "box", "global"} {
		t.Run(scope, func(t *testing.T) {
			testOwnerGroupWait(t, scope, 0, false, open)
		})
	}
	t.Run("timed", func(t *testing.T) {
		testOwnerGroupWait(t, "box", time.Minute, false, open)
	})
}

func testOwnerGroupWait(t *testing.T, scope string, duration time.Duration, expire bool, open func(*testing.T) *Store) {
	t.Helper()
	ctx := t.Context()
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "first", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}}, {ID: "second", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}}}}
	var timeout *int64
	if duration > 0 {
		ms := duration.Milliseconds()
		timeout = &ms
	}
	capacity := 1
	for i := range plan.Jobs {
		plan.Jobs[i].Concurrency = []nodewire.ConcurrencySpec{{Group: "shared", Scope: &scope, Capacity: &capacity, QueueTimeoutMS: timeout}}
	}
	var stores []*Store
	if open != nil {
		stores = append(stores, open(t))
	}
	tenant, admitted, actor := acceptLocalOwnerPlan(t, plan, stores...)
	for _, s := range []string{"first", "second"} {
		if _, err := tenant.TransitionNode(ctx, ReadyNode{Ref: runspec.NodeRef{RunID: runspec.RunID(admitted.RunID), NodeID: runspec.NodeID(s)}, Actor: actor}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string) runstate.ReconciledNode {
		r, err := tenant.ReconcileNode(ctx, ReconcileRequest{Ref: runspec.NodeRef{RunID: runspec.RunID(admitted.RunID), NodeID: runspec.NodeID(id)}, Actor: actor, Policy: runstate.SourceNone})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := claim("first")
	if first.Claim == nil {
		t.Fatalf("first job received no claim: %+v", first)
	}
	ref := first.Node.Ref
	holder := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: first.Claim.CapabilityPrefix}, CapabilityPrefix: first.Claim.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: ref.RunID, NodeID: ref.NodeID, Holder: first.Claim.Holder, Generation: first.Claim.Generation}}
	perm, err := tenant.MayStart(ctx, runstate.CapacityBinding{RunID: admitted.RunID, NodeID: "first", Generation: int64(first.Claim.Generation)}, holder)
	if err != nil || perm.Kind != runstate.AcquireGranted {
		t.Fatalf("permission %+v %v", perm, err)
	}
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: holder, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	allowed := func() bool {
		snap, err := tenant.ReadOwnerSnapshot(ctx, actor.Authority, admitted.RunID)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range snap.Nodes {
			if n.Ref.NodeID == "second" {
				visible := n.OwnerExecution != nil && n.OwnerExecution.Allowed
				probe, err := tenant.ProbeOwnerPlacement(ctx, actor.Authority, admitted.RunID, []runspec.NodeID{"second"})
				if err != nil || probe.Allowed["second"] != visible {
					t.Fatalf("placement probe %+v, snapshot %t, error %v", probe.Allowed, visible, err)
				}
				return visible
			}
		}
		t.Fatal("second job missing from owner snapshot")
		return false
	}
	before := allowed()
	blocked := claim("second")
	if before != (timeout != nil) || blocked.Kind != runstate.Dispatch || blocked.Claim != nil || allowed() {
		t.Fatalf("full group: owner offered %t before attempt, result %s, timed=%t", before, blocked.Kind, timeout != nil)
	}
	if expire {
		end := tenant.s.now().Add(duration)
		tenant.s.clock = func() time.Time { return end }
		if !allowed() {
			t.Fatal("expired group wait did not reach the claim transaction")
		}
		next := claim("second")
		if next.Kind != runstate.KeepTerminal || next.Node.Status != runstate.StatusDone || next.Claim != nil {
			t.Fatalf("expired group wait: %+v", next)
		}
		return
	}
	if _, err := tenant.TransitionNode(ctx, ReportNode{Ref: ref, Actor: holder, Outcome: runstate.NodeSuccess, SourceAttempt: sourceAttempt(1)}); err != nil {
		t.Fatal(err)
	}
	after := allowed()
	next := claim("second")
	if !after || next.Kind != runstate.Execute || next.Claim == nil {
		t.Fatal("release failed to unblock second")
	}
}
