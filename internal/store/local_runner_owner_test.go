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

type ownedLocalRun struct {
	store         *Store
	tenant        *Tenant
	first, second LocalRunnerInstance
	intake        IntakeRequest
	admitted      AdmissionResult
	actor         runstate.Actor
	owner         string
}

// safety: the first runner is active and owns the run through its award; the second is only registered.
func newOwnedLocalRun(t *testing.T) ownedLocalRun {
	t.Helper()
	ctx := t.Context()
	s := localRunnerStore(t)
	tenant, in, _ := intakeFixture(t, s)
	tenant.team, in.Request.Team = DefaultTeam, string(DefaultTeam)
	in.Request.Origin = runspec.OriginLocal
	in.Request.Git.Repository.Key = "git:example.com/repo"
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	first := registerLocalRunner(t, s, "first")
	second := registerLocalRunner(t, s, "second")
	principal, err := s.AsOperator().ResolveAuthority(ctx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: first.CapabilityPrefix})
	if err != nil {
		t.Fatal(err)
	}
	in.Authority = *principal.Capability.Parent
	admitted, err := tenant.AdmitRun(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AsOperator().ActivateLocalRunner(ctx, localRunnerSubject, first.ID); err != nil {
		t.Fatal(err)
	}
	owner, err := s.AsOperator().ClaimUnit(ctx, UnitDemand{CapabilityPrefix: first.CapabilityPrefix, Target: &UnitRef{Kind: capability.UnitTrigger, RunID: runspec.RunID(admitted.RunID)}})
	if err != nil {
		t.Fatal(err)
	}
	actor := runstate.Actor{Kind: runstate.ActorRunHost, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: owner.Award.CapabilityPrefix}, CapabilityPrefix: owner.Award.CapabilityPrefix, Owner: owner.Owner}
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "held", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}, Children: []nodewire.ChildPipeline{{Pipeline: "child"}}}, {ID: "fresh", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}}, Needs: []string{"held"}}}}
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
	return ownedLocalRun{store: s, tenant: tenant, first: first, second: second, intake: in, admitted: admitted, actor: actor, owner: owner.Award.CapabilityPrefix}
}

func TestLocalRunnerRollStopsOwnerSelfClaimsAndPreservesHeldWork(t *testing.T) {
	ctx := t.Context()
	run := newOwnedLocalRun(t)
	s, tenant, in, second, admitted, actor := run.store, run.tenant, run.intake, run.second, run.admitted, run.actor
	snapshot, err := tenant.ReadOwnerSnapshot(ctx, actor.Authority, admitted.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range snapshot.Nodes {
		if node.OwnerExecution == nil || !node.OwnerExecution.Allowed {
			t.Fatalf("active owner's placement was denied: %+v", node.OwnerExecution)
		}
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(admitted.RunID), NodeID: "held"}
	held, err := tenant.ReconcileNode(ctx, ReconcileRequest{Ref: ref, Actor: actor, Policy: runstate.SourceNone})
	if err != nil || held.Kind != runstate.Execute || held.Claim == nil {
		t.Fatalf("active self claim: %+v %v", held, err)
	}
	holder := runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: held.Claim.CapabilityPrefix}, CapabilityPrefix: held.Claim.CapabilityPrefix, NodeFence: runspec.NodeFence{RunID: ref.RunID, NodeID: ref.NodeID, Holder: held.Claim.Holder, Generation: held.Claim.Generation}}
	permission, err := tenant.MayStart(ctx, runstate.CapacityBinding{RunID: admitted.RunID, NodeID: string(ref.NodeID), Generation: int64(held.Claim.Generation)}, holder)
	if err != nil || permission.Kind != runstate.AcquireGranted {
		t.Fatalf("held admission: %+v %v", permission, err)
	}
	if _, err := tenant.TransitionNode(ctx, StartNode{Ref: ref, Actor: holder, SourceAttempt: sourceAttempt(0)}); err != nil {
		t.Fatal(err)
	}
	if err := s.AsOperator().ActivateLocalRunner(ctx, localRunnerSubject, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AsOperator().RenewUnit(ctx, run.owner, false); err != nil {
		t.Fatal("draining owner renewal:", err)
	}
	if _, err := s.AsOperator().RenewUnit(ctx, held.Claim.CapabilityPrefix, false); err != nil {
		t.Fatal("draining held job renewal:", err)
	}
	if _, err := tenant.ReadOwnerSnapshot(ctx, actor.Authority, admitted.RunID); err != nil {
		t.Fatal("draining owner cannot await its held job:", err)
	}
	child := in
	child.Authority, child.IdempotencyKey = holder.Authority, "held-child"
	child.Request.Pipeline = "child"
	child.Request.Lineage = runspec.Lineage{ParentRunID: admitted.RunID, ParentJobID: string(ref.NodeID)}
	if _, err := tenant.AdmitRun(ctx, child); err != nil {
		t.Fatal("draining job cannot admit a child:", err)
	}
	if _, err := tenant.TransitionNode(ctx, ReportNode{Ref: ref, Actor: holder, Outcome: runstate.NodeSuccess, SourceAttempt: sourceAttempt(1)}); err != nil {
		t.Fatal("draining held job report:", err)
	}
	snapshot, err = tenant.ReadOwnerSnapshot(ctx, actor.Authority, admitted.RunID)
	if err != nil {
		t.Fatal("draining owner observation:", err)
	}
	for _, node := range snapshot.Nodes {
		if node.OwnerExecution != nil && node.OwnerExecution.Allowed {
			t.Errorf("draining owner can self-claim %s", node.Ref.NodeID)
		}
	}
	fresh := runspec.NodeRef{RunID: ref.RunID, NodeID: "fresh"}
	miss, err := tenant.ReconcileNode(ctx, ReconcileRequest{Ref: fresh, Actor: actor, Policy: runstate.SourceNone})
	if err != nil || miss.Kind != runstate.Dispatch || miss.Claim != nil || miss.Node.ReadyAt == nil {
		t.Fatalf("draining owner must dispatch fresh work: %+v %v", miss, err)
	}
	claimed, err := s.AsOperator().ClaimUnit(ctx, UnitDemand{CapabilityPrefix: second.CapabilityPrefix, Target: &UnitRef{Kind: capability.UnitNode, RunID: fresh.RunID, NodeID: fresh.NodeID}})
	if err != nil || claimed.Award.CapabilityPrefix == "" {
		t.Fatalf("successor fresh claim: %+v %v", claimed, err)
	}
	if _, err := tenant.ReadOwnerSnapshot(ctx, actor.Authority, admitted.RunID); err != nil {
		t.Fatal("draining owner cannot await successor:", err)
	}
}

func TestLocalRunnerClaimsUseNearestRegisteredAncestor(t *testing.T) {
	s := localRunnerStore(t)
	first := registerLocalRunner(t, s, "first")
	if err := s.AsOperator().ActivateLocalRunner(t.Context(), localRunnerSubject, first.ID); err != nil {
		t.Fatal(err)
	}
	delegate := func(parent string) string {
		t.Helper()
		issued, err := s.AsOperator().DelegateCapability(t.Context(), capability.DelegateSpec{
			Parent: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: parent}, Audience: capability.Controller,
			Grants: []capability.Grant{capability.NodesClaim, capability.TriggersClaim}, Binding: capability.Binding{Kind: capability.BindingNone},
		})
		if err != nil {
			t.Fatal(err)
		}
		return issued.Capability.Prefix
	}
	input := first
	input.ID, input.Machine, input.State, input.CapabilityPrefix = "second", "", "", delegate(first.CapabilityPrefix)
	second, err := s.AsOperator().RegisterLocalRunner(t.Context(), localRunnerSubject, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AsOperator().ActivateLocalRunner(t.Context(), localRunnerSubject, second.ID); err != nil {
		t.Fatal(err)
	}
	descendant := delegate(second.CapabilityPrefix)
	demand := localRunnerTrigger(t, s, "first-work", 1)
	demand.CapabilityPrefix = descendant
	claimed, err := s.AsOperator().ClaimUnit(t.Context(), demand)
	if err != nil {
		t.Fatal("nearest active runner lost to its draining ancestor:", err)
	}
	if err := s.AsOperator().SettleJoinedLocalRunner(t.Context(), localRunnerSubject, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AsOperator().RenewUnit(t.Context(), claimed.Award.CapabilityPrefix, false); err != nil {
		t.Fatal("joining the parent expired its separately registered descendant's work:", err)
	}
	if err := s.AsOperator().DrainLocalRunner(t.Context(), localRunnerSubject, second.ID); err != nil {
		t.Fatal(err)
	}
	demand = localRunnerTrigger(t, s, "next-work", 2)
	demand.CapabilityPrefix = descendant
	if _, err := s.AsOperator().ClaimUnit(t.Context(), demand); !errors.Is(err, ErrNotFound) {
		t.Fatalf("draining registered ancestor admitted a descendant: %v", err)
	}
}

func TestRetiringLocalRunnerClaimsNoNewRunWithoutASuccessor(t *testing.T) {
	ctx := t.Context()
	run := newOwnedLocalRun(t)
	op := run.store.AsOperator()
	if err := op.DrainLocalRunner(ctx, localRunnerSubject, run.first.ID); err != nil {
		t.Fatal(err)
	}
	op.SetRetiringLocalRunner(run.first.ID)
	fresh := localRunnerTrigger(t, run.store, "fresh-run", 2)
	queued := UnitDemand{Kinds: []capability.UnitKind{capability.UnitTrigger}}
	held := UnitDemand{Target: &UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(run.admitted.RunID), NodeID: "held"}}
	for _, tc := range []struct {
		name, claimant string
		demand         UnitDemand
	}{
		{"runner names a new run", run.first.CapabilityPrefix, fresh},
		{"runner polls the queue", run.first.CapabilityPrefix, queued},
		{"runner names a job of its held run", run.first.CapabilityPrefix, held},
		{"held run's owner names a new run", run.owner, fresh},
		{"registered runner names a new run", run.second.CapabilityPrefix, fresh},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.demand.CapabilityPrefix = tc.claimant
			if claimed, err := op.ClaimUnit(ctx, tc.demand); err == nil {
				t.Fatalf("claimed %+v", claimed.Award)
			}
		})
	}
	if err := op.ActivateLocalRunner(ctx, localRunnerSubject, run.second.ID); err != nil {
		t.Fatal(err)
	}
	fresh.CapabilityPrefix = run.second.CapabilityPrefix
	if _, err := op.ClaimUnit(ctx, fresh); err != nil {
		t.Fatal("the new run was not waiting for the next active runner:", err)
	}
}

func TestSelfDrainedLocalRunnerLeavesHeldRunsJobsForASuccessor(t *testing.T) {
	ctx := t.Context()
	run := newOwnedLocalRun(t)
	op, runID := run.store.AsOperator(), run.admitted.RunID
	if err := op.DrainLocalRunner(ctx, localRunnerSubject, run.first.ID); err != nil {
		t.Fatal(err)
	}
	snapshot, err := run.tenant.ReadOwnerSnapshot(ctx, run.actor.Authority, runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range snapshot.Nodes {
		if node.OwnerExecution != nil && node.OwnerExecution.Allowed {
			t.Errorf("self-drained runner's owner may start %s", node.Ref.NodeID)
		}
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "held"}
	next, err := run.tenant.ReconcileNode(ctx, ReconcileRequest{Ref: ref, Actor: run.actor, Policy: runstate.SourceNone})
	if err != nil || next.Kind != runstate.Dispatch || next.Claim != nil || next.Node.ReadyAt == nil {
		t.Errorf("self-drained runner's next job = %s, claim %v, %v; want it left ready", next.Kind, next.Claim, err)
	}
	if held, err := op.RetiringLocalRunnerHoldsRun(ctx, runID); held || err != nil {
		t.Errorf("self-drained runner's run is admitted while the controller drains: %t, %v", held, err)
	}
}

func TestRetiringLocalRunnerFinishesHeldRunsUntilASuccessorActivates(t *testing.T) {
	ctx := t.Context()
	run := newOwnedLocalRun(t)
	op, runID := run.store.AsOperator(), run.admitted.RunID
	localRunnerTrigger(t, run.store, "unclaimed", 2)
	direct := localRunnerTrigger(t, run.store, "held-without-a-runner", 3)
	direct.CapabilityPrefix = run.intake.Authority.ID
	if _, err := op.ClaimUnit(ctx, direct); err != nil {
		t.Fatal(err)
	}
	localRunnerTrigger(t, run.store, "foreign-team", 4)
	rewriteSchemaExec(t, run.store.db, `INSERT INTO teams(name,created_at,updated_at) VALUES ('foreign',1,1)`)
	rewriteSchemaExec(t, run.store.db, `PRAGMA foreign_keys=OFF`)
	rewriteSchemaExec(t, run.store.db, `UPDATE triggers SET team='foreign',status='claimed',claimed_by='other',claimed_at=1,lease_expires_at=1,generation=1,capability_prefix=? WHERE id='foreign-team'`, run.first.CapabilityPrefix)
	check := func(when string, want bool) {
		t.Helper()
		for id, expected := range map[string]bool{runID: want, "unclaimed": false, "held-without-a-runner": false, "foreign-team": false, "missing": false, "": false} {
			if got, err := op.RetiringLocalRunnerHoldsRun(ctx, id); err != nil || got != expected {
				t.Errorf("%s: run %q held by the retiring runner = %t, %v; want %t", when, id, got, err, expected)
			}
		}
	}
	allowed := func(node runspec.NodeID) bool {
		t.Helper()
		snapshot, err := run.tenant.ReadOwnerSnapshot(ctx, run.actor.Authority, runID)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range snapshot.Nodes {
			if row.Ref.NodeID == node {
				return row.OwnerExecution != nil && row.OwnerExecution.Allowed
			}
		}
		t.Fatalf("snapshot lost job %s", node)
		return false
	}
	op.SetRetiringLocalRunner(run.first.ID)
	check("active", false)
	if err := op.DrainLocalRunner(ctx, localRunnerSubject, run.first.ID); err != nil {
		t.Fatal(err)
	}
	check("draining", true)
	op.SetRetiringLocalRunner(run.second.ID)
	check("another runner retiring", false)
	op.SetRetiringLocalRunner("")
	check("no longer retiring", false)
	op.SetRetiringLocalRunner(run.first.ID)
	elsewhere := registerLocalRunner(t, run.store, "elsewhere")
	rewriteSchemaExec(t, run.store.db, `UPDATE local_runner_instances SET machine='elsewhere',state='active' WHERE id=?`, elsewhere.ID)
	check("active runner on another machine", true)
	if !allowed("held") {
		t.Fatal("a retiring runner with no successor cannot start its held run's next job")
	}
	ref := runspec.NodeRef{RunID: runspec.RunID(runID), NodeID: "held"}
	claimed, err := run.tenant.ReconcileNode(ctx, ReconcileRequest{Ref: ref, Actor: run.actor, Policy: runstate.SourceNone})
	if err != nil || claimed.Kind != runstate.Execute || claimed.Claim == nil {
		t.Fatalf("held run's next job = %+v, %v; want its owner to execute it", claimed, err)
	}
	if err := op.ActivateLocalRunner(ctx, localRunnerSubject, run.second.ID); err != nil {
		t.Fatal(err)
	}
	check("replaced", false)
	if allowed("fresh") {
		t.Fatal("a replaced runner can still start its held run's next job")
	}
	if err := op.DrainLocalRunner(ctx, localRunnerSubject, run.second.ID); err != nil {
		t.Fatal(err)
	}
	check("successor drained too", true)
	if err := op.StopLocalRunner(ctx, localRunnerSubject, run.first.ID); err != nil {
		t.Fatal(err)
	}
	check("stopped", false)
}
