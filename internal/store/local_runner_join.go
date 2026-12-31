package store

import (
	"context"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// SettleJoinedLocalRunner ends the leases of a runner whose process and children the controller has joined.
// A drain or a runner's own stop notification cannot establish that no child is still executing.
func (o *Operator) SettleJoinedLocalRunner(ctx context.Context, subject, id string) error {
	var claims []joinedClaim
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		if err := changeLocalRunnerTx(ctx, tx, subject, id, runstate.LocalRunnerStopped); err != nil {
			return err
		}
		instance, err := readLocalRunnerTx(ctx, tx, id)
		if err != nil {
			return err
		}
		claims, err = joinedClaimsTx(ctx, tx, instance.CapabilityPrefix)
		if err != nil {
			return err
		}
		units := make([]UnitRef, len(claims))
		for i, claim := range claims {
			units[i] = claim.UnitRef
		}
		if err := o.lockUnitsTx(ctx, tx, units); err != nil {
			return err
		}
		expiry := tx.now(ctx).UnixNano()
		for _, claim := range claims {
			if err := shortenUnitLeaseTx(ctx, tx, claim.team, claim.UnitRef, claim.generation, expiry); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// safety: Commit the shortened leases before reaping so a restart can finish recovery.
	var failures error
	for _, claim := range claims {
		target := expiredUnit{team: claim.team, kind: claim.Kind, sourceGeneration: claim.SourceGeneration}
		target.ref.RunID, target.ref.NodeID = claim.RunID, claim.NodeID
		_, err := o.reapUnit(ctx, target)
		failures = errors.Join(failures, err)
	}
	return failures
}

type joinedClaim struct {
	UnitRef
	team       Team
	generation int64
}

// safety: A separately registered descendant has its own process and can still hold live claims.
const runnerClaimsSQL = `WITH RECURSIVE live(team,kind,run_id,node_id,source_generation,generation,prefix) AS (
 SELECT team,unit_kind,id,'',0,generation,capability_prefix FROM triggers WHERE team=? AND status='claimed'
 UNION ALL SELECT team,'eval',run_id,source_node_id,source_generation,generation,capability_prefix FROM eval_units WHERE team=? AND status IN ('claimed','running')
 UNION ALL SELECT team,'node',run_id,node_id,0,generation,capability_prefix FROM nodes WHERE team=? AND claimed_by IS NOT NULL AND status<>'done'
), parents(team,kind,run_id,node_id,source_generation,generation,prefix) AS (
 SELECT * FROM live
 UNION ALL SELECT p.team,p.kind,p.run_id,p.node_id,p.source_generation,p.generation,c.parent_id
 FROM parents p JOIN capabilities c ON c.team=? AND c.prefix=p.prefix AND c.parent_kind='capability'
 WHERE NOT EXISTS (SELECT 1 FROM local_runner_instances r WHERE r.capability_prefix=p.prefix)
)
`

const joinedClaimsSQL = runnerClaimsSQL + `SELECT team,kind,run_id,node_id,source_generation,generation FROM parents WHERE prefix=?
ORDER BY CASE kind WHEN 'node' THEN 0 WHEN 'eval' THEN 1 ELSE 2 END,run_id,node_id,source_generation`

func joinedClaimsTx(ctx context.Context, tx *storeTx, prefix string) (_ []joinedClaim, err error) {
	rows, err := tx.queryContext(ctx, joinedClaimsSQL, DefaultTeam, DefaultTeam, DefaultTeam, DefaultTeam, prefix)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	var result []joinedClaim
	for rows.Next() {
		var claim joinedClaim
		if err := rows.Scan(&claim.team, &claim.Kind, &claim.RunID, &claim.NodeID, &claim.SourceGeneration, &claim.generation); err != nil {
			return nil, err
		}
		result = append(result, claim)
	}
	return result, rows.Err()
}
