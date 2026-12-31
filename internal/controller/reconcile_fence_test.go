package controller

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestReconciledFenceRefusesMismatchedClaimGeneration(t *testing.T) {
	server, tenant, owner := engineOwnerWithPendingJob(t)
	result, err := tenant.ReconcileNode(t.Context(), store.ReconcileRequest{
		Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Policy: runstate.SourceNone, Actor: engineActor(owner),
	})
	if err != nil || result.Claim == nil || result.Kind != runstate.Execute {
		t.Fatalf("fixture did not award execution: %v", err)
	}
	if _, err := server.reconciledFence(t.Context(), "a", result); err != nil {
		t.Fatalf("reconcile rejected its own award: %v", err)
	}
	result.Claim.Generation++
	if _, err := server.reconciledFence(t.Context(), "a", result); err == nil || err.Error() != "reconciliation award differs from its persisted job fence" {
		t.Fatalf("expected a mismatched-fence refusal, got %v", err)
	}
}
