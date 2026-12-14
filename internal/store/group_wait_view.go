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
	if hostOnlyRun(run) && placement.ineligible == nil {
		return nil
	}
	probe := *tx
	probe.claimCapacity = nil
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
			if probe.claimCapacity == nil {
				probe.claimCapacity = &claimCapacitySearch{accounting: make(map[claimCapacityKey]concurrencyAccounting), queues: make(map[claimCapacityKey]queueOrder)}
			}
			fits, err := claimGroupFitTx(ctx, &probe, team, row.Ref, group, placement.host)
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
