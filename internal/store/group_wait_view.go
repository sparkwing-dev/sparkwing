package store

import (
	"context"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func fillGroupWaitsTx(ctx context.Context, tx *storeTx, team Team, snapshot *RunSnapshot, placement runHostPlacement) error {
	run, now := snapshot.Run, snapshot.StoreNow
	if run.FinishedAt != nil || run.CancelRequestedAt != nil || run.Request.Request.Mode != runspec.IntakeExecute ||
		(run.State != runstate.RunPending && run.State != runstate.RunRunning) {
		return nil
	}
	hostOnly := hostOnlyRun(run)
	if hostOnly && placement.ineligible == nil {
		return nil
	}
	// safety: host eligibility already applies the execution deadline.
	deadlineChecked := hostOnly
	claimWait := runClaimWait(run).Value
	for i, row := range snapshot.Nodes {
		if len(row.Execution.Concurrency) == 0 || row.Status != runstate.StatusPending || row.ReadyAt == nil || row.ReadyAt.After(now) ||
			row.ClaimedBy != "" || row.CapabilityPrefix != "" || row.CancelRequestedAt != nil || row.StatusDetail != "" ||
			placement.ineligible[string(row.Ref.NodeID)] != "" || groupWaitExpired(row, now) {
			continue
		}
		if claimWait > 0 && (row.QueueStartedAt == nil || !row.QueueStartedAt.Add(claimWait).After(now)) {
			continue
		}
		for _, group := range row.Execution.Concurrency {
			if !preclaimQueueGroup(group) || group.Scope == "box" && placement.host == "" {
				continue
			}
			if !deadlineChecked {
				var expired bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM triggers WHERE team=? AND id=? AND expires_at<=?)`, team, run.ID, now.UnixNano()).Scan(&expired); err != nil {
					return err
				}
				if expired {
					return nil
				}
				deadlineChecked = true
			}
			if tx.claimCapacity == nil {
				// safety: this fixed read snapshot reuses observations and collects no claim exclusions.
				tx.claimCapacity = &claimCapacitySearch{accounting: make(map[claimCapacityKey]concurrencyAccounting), queues: make(map[claimCapacityKey]queueOrder)}
			}
			fits, err := claimGroupFitTx(ctx, tx, team, row.Ref, group, placement.host)
			if err != nil {
				return err
			}
			if !fits {
				snapshot.Nodes[i].StatusDetail = "waiting for concurrency group capacity (" + group.Scope + " scope)"
				break
			}
		}
	}
	return nil
}
