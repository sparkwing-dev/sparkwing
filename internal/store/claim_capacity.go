package store

import (
	"context"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

var errClaimCapacityUnavailable = notFound("concurrency capacity", "")

func claimCapacityReadyTx(ctx context.Context, tx *storeTx, prefix string, team Team, unit UnitRef) (bool, error) {
	if unit.Kind != capability.UnitNode {
		return true, nil
	}
	// safety: the capacity probe reads the node without acquiring billing locks.
	probe := *tx
	probe.snapshotRead = true
	tx = &probe
	row, err := readNodeTx(ctx, tx, team, runspec.NodeRef{RunID: unit.RunID, NodeID: unit.NodeID})
	if err != nil {
		return false, err
	}
	var host string
	return nodeClaimCapacityReadyTx(ctx, tx, prefix, team, row, &host)
}

func nodeClaimCapacityReadyTx(ctx context.Context, tx *storeTx, prefix string, team Team, row runstate.NodeRow, host *string) (bool, error) {
	unit := UnitRef{Kind: capability.UnitNode, RunID: row.Ref.RunID, NodeID: row.Ref.NodeID}
	now := tx.now(ctx)
	if groupWaitExpired(row, now) {
		noteGroupWait(tx, unit, row, now)
		return false, nil
	}
	for _, group := range row.Execution.Concurrency {
		if !preclaimQueueGroup(group) {
			continue
		}
		if group.Scope == "box" && *host == "" {
			chain, err := teamAuthorityChainTx(ctx, tx, team, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: prefix}, false, sameTeamOrCloudLauncher)
			if err != nil {
				return false, err
			}
			*host = awardExecutionHost(chain, runspec.SealedRequest{}, false)
		}
		ready, err := claimGroupFitTx(ctx, tx, team, row.Ref, group, *host)
		if err != nil || !ready {
			if err == nil {
				noteGroupWait(tx, unit, row, now)
			}
			return false, err
		}
	}
	return true, nil
}

func preclaimQueueGroup(group runspec.Concurrency) bool {
	return (group.OnLimit == "" || group.OnLimit == onLimitQueue) && max(group.Cost, 1) <= max(group.Capacity, 1)
}

func claimGroupFitTx(ctx context.Context, tx *storeTx, team Team, ref runspec.NodeRef, group runspec.Concurrency, host string) (bool, error) {
	run, node := string(ref.RunID), string(ref.NodeID)
	key, err := capacityScopeKey(run, node, group.Scope, group.Group, host)
	if errors.Is(err, errLauncherHostPending) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	now := tx.now(ctx).UnixNano()
	acct, err := tx.claimCapacity.read(ctx, tx, team, key, now)
	if err != nil {
		return false, err
	}
	req := acquireSlotRequest{
		Key: key, HolderID: run + "/" + nodeIDOrDash(node), RunID: run, NodeID: node,
		Policy: onLimitQueue, Capacity: max(group.Capacity, 1), Cost: max(group.Cost, 1),
	}
	fits, err := concurrencyFitsTx(ctx, tx, team, req, now, acct, false)
	if err == nil && !fits {
		tx.claimCapacity.block(team, key, req.Capacity, req.Cost, acct)
	}
	return fits, err
}
