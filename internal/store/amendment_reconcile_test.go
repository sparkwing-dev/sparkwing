package store

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestRunHostCancelPreservesHolderResultRights(t *testing.T) {
	tenant, _, actor := reconcileFixture(t)
	change := nodeTransition{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Actor: actor, To: runstate.NodeCancelled, Cause: causeCancel}
	first, err := tenant.TransitionNode(t.Context(), change)
	if err != nil || !first.CancelRequested {
		t.Fatalf("owner cancellation: %+v, %v", first, err)
	}
	second, err := tenant.TransitionNode(t.Context(), change)
	if err != nil || !second.Replayed || !second.CancelRequested || second.StateSeq != first.StateSeq {
		t.Fatalf("cancel replay: %+v, %v", second, err)
	}
	row, err := tenant.ReadNode(t.Context(), change.Ref)
	if err != nil || row.Status != runstate.StatusRunning || row.CapabilityPrefix != "claim" || row.CancelRequestedAt == nil {
		t.Fatalf("holder overwritten: %+v, %v", row, err)
	}
	change.Actor = runstate.Actor{Kind: runstate.ActorHolder, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "claim"}, CapabilityPrefix: "claim", NodeFence: runspec.NodeFence{RunID: "run", NodeID: "job", Holder: "runner", Generation: 2}}
	change.Cause = runstate.CauseReport
	change.SourceAttempt = sourceAttempt(3)
	if _, err := tenant.TransitionNode(t.Context(), change); err != nil {
		t.Fatal(err)
	}
	events, err := tenant.ReadStateEvents(t.Context(), "run", 0, 10)
	if err != nil || len(events) != 2 || events[0].Kind != "job_cancel_requested" || events[1].Kind != "job_cancelled" {
		t.Fatalf("cancel events: %+v, %v", events, err)
	}
}
