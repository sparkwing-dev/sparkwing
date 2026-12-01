package nodehost

import (
	"context"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// safety: settling a cancelled claim must outlive the cancellation that caused it, which can also end the job's
// and the owner's contexts; the timeout still bounds a store that does not answer.
const cancellationSettleTimeout = 30 * time.Second

func settleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cancellationSettleTimeout)
}

func persistedNodeCancellation(ctx context.Context, readSnapshot func(context.Context, string) (store.RunSnapshot, error), input NodeInput, failure error) *lease.CancelError {
	if failure == nil {
		return nil
	}
	// safety: a sensitive startup request can observe cancellation before the next lease renewal.
	ctx, cancel := settleContext(ctx)
	defer cancel()
	snapshot, err := readSnapshot(ctx, input.Accepted.RunID)
	if err != nil {
		return nil
	}
	for _, row := range snapshot.Nodes {
		if row.Ref.NodeID == runspec.NodeID(input.NodeID) && row.Generation == input.Generation && row.Attempt == input.Attempt &&
			row.ClaimedBy == input.Authority.Holder && row.CapabilityPrefix == input.Authority.CapabilityPrefix &&
			(snapshot.Run.CancelRequestedAt != nil || row.CancelRequestedAt != nil) {
			return &lease.CancelError{Reason: string(hosterr.ReasonCancelled)}
		}
	}
	return nil
}
