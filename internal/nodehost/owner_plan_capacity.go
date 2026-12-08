package nodehost

import (
	"context"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

type queuedRelease struct {
	kind       store.DecisionKind
	generation runspec.ClaimGeneration
	sequence   int64
	change     store.NodeCommand
}

func (queuedRelease) Error() string { return "waiting for plan capacity" }

func currentQueuedReleases(snapshot store.RunSnapshot, queued map[string]queuedRelease) map[string]queuedRelease {
	current := make(map[string]queuedRelease, len(queued))
	for _, row := range snapshot.Nodes {
		id := string(row.Ref.NodeID)
		wait, ok := queued[id]
		if ok && string(row.Ref.RunID) == snapshot.Run.ID && wait.generation == row.Generation && wait.sequence == row.StateSeq {
			current[id] = wait
		}
	}
	return current
}

// perf: one refused release polls the plan group for the run. The store checks that
// this job still needs the group before granting capacity or superseding another run.
func (h *OwnerHost) retryPlanRelease(ctx context.Context, input RunInput, ref runspec.NodeRef, release queuedRelease, publishing *workerSlot) error {
	for {
		if err := deferRelease(ctx); err != nil {
			return err
		}
		var applied runstate.Applied
		var err error
		if release.change == nil {
			applied, err = h.Store.ReleaseEvaluation(ctx, ref, input.Owner)
		} else {
			if err = publishing.take(ctx); err != nil {
				return err
			}
			applied, err = h.Store.TransitionNode(ctx, release.change)
			publishing.give()
		}
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if settledElsewhere(err) {
				return nil
			}
			if !transitionRefused(err, store.ReasonHolderRights) {
				return err
			}
			snapshot, readErr := h.Store.ReadSnapshot(ctx, input.RunID)
			if readErr != nil {
				return errors.Join(err, readErr)
			}
			if snapshot.Run.CancelRequestedAt != nil || snapshot.Run.FinishedAt != nil {
				return nil
			}
			row, ok := ownerNode(snapshot, string(ref.NodeID))
			if ok && (row.Generation != release.generation || row.StateSeq != release.sequence) {
				return nil
			}
			return err
		}
		if !applied.Waiting {
			return nil
		}
	}
}
