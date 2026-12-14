//go:build unix

package localcontroller

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestLocalRunViewExplainsBoxGroupWaitUntilRelease(t *testing.T) {
	ctx := t.Context()
	scope := "box"
	job := nodewire.JobSpec{
		ID: "holder", Inline: true, ResultStep: "run", Steps: []nodewire.StepSpec{{ID: "run"}},
		Concurrency: []nodewire.ConcurrencySpec{{Group: "shared", Scope: &scope}},
	}
	waiting, ineligible := job, job
	waiting.ID = "waiting"
	ineligible.ID, ineligible.Requires = "ineligible", []string{"host=other"}
	award := openLocalAward(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{job, waiting, ineligible}})
	subject := award.principal.Capability.Subject
	if subject.Kind != capability.SubjectLocal {
		t.Fatalf("owner subject = %v, want a local peer", subject)
	}
	tenant := award.binding.Tenant
	holder, err := tenant.ReconcileNode(ctx, store.ReconcileRequest{
		Ref:   runspec.NodeRef{RunID: runspec.RunID(award.admitted.RunID), NodeID: "holder"},
		Actor: award.actor, Policy: runstate.SourceNone,
	})
	if err != nil || holder.Claim == nil {
		t.Fatalf("holder claim missing: %v", err)
	}
	if err := award.private.AdoptClaim(ctx, holder); err != nil {
		t.Fatal(err)
	}
	binding := runstate.CapacityBinding{RunID: award.admitted.RunID, NodeID: "holder", Generation: int64(holder.Claim.Generation)}
	actor := runstate.Actor{Kind: runstate.ActorHolder}
	permit, err := award.private.MayStart(ctx, binding, actor)
	if err != nil || permit.Kind != runstate.AcquireGranted {
		t.Fatalf("holder permit = %v, err = %v, want granted", permit.Kind, err)
	}
	for _, id := range []runspec.NodeID{"waiting", "ineligible"} {
		if _, err := tenant.TransitionNode(ctx, store.ReadyNode{Ref: runspec.NodeRef{RunID: holder.Node.Ref.RunID, NodeID: id}, Actor: award.actor}); err != nil {
			t.Fatal(err)
		}
	}
	key := runspec.ConcurrencyKey("job", "box", subject.ID, "shared")
	check := func(wantDetail string, wantUsed int) {
		t.Helper()
		group, err := tenant.GetConcurrencyState(ctx, key)
		if err != nil || group == nil || group.UsedCost != wantUsed || len(group.Waiters) != 0 {
			t.Fatalf("box group = %+v, err = %v, want used cost %d and no waiters", group, err, wantUsed)
		}
		view, err := tenant.ReadRunView(ctx, award.admitted.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Snapshot.Nodes) != 3 {
			t.Fatalf("status returned %d jobs, want 3", len(view.Snapshot.Nodes))
		}
		if view.HostIneligible["waiting"] != "" || view.HostIneligible["ineligible"] == "" {
			t.Fatalf("host eligibility = %v", view.HostIneligible)
		}
		for _, node := range view.Snapshot.Nodes {
			switch node.Ref.NodeID {
			case "waiting":
				if node.StatusDetail != wantDetail || node.Generation != 0 || node.Attempt != 0 {
					t.Errorf("waiting job detail = %q at generation %d, attempt %d, want %q at generation and attempt 0", node.StatusDetail, node.Generation, node.Attempt, wantDetail)
				}
			case "ineligible":
				if node.StatusDetail != "" {
					t.Errorf("ineligible job has group wait %q", node.StatusDetail)
				}
			}
		}
	}
	check("waiting for concurrency group capacity (box scope)", 1)
	if err := award.private.RelinquishStart(ctx, binding, actor); err != nil {
		t.Fatal(err)
	}
	check("", 0)
}
