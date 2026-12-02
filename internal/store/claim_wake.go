package store

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
)

type claimWakeKey struct{}

type claimWakeDeadline struct {
	searched time.Time
	sampled  time.Time
	until    time.Time
	next     time.Time
}

func claimWakeFrom(ctx context.Context) *claimWakeDeadline {
	wake, _ := ctx.Value(claimWakeKey{}).(*claimWakeDeadline)
	return wake
}

func noteClaimWake(ctx context.Context, at time.Time) {
	if wake := claimWakeFrom(ctx); wake != nil && at.After(wake.searched) && at.Before(wake.until) && (wake.next.IsZero() || at.Before(wake.next)) {
		wake.next = at
	}
}

func scanClaimWake(ctx context.Context, row rowScanner) error {
	var ns sql.NullInt64
	if err := row.Scan(&ns); err != nil {
		return err
	}
	if ns.Valid {
		noteClaimWake(ctx, time.Unix(0, ns.Int64))
	}
	return nil
}

const futureClaimNode = `a.status='pending' AND a.ready_at IS NOT NULL AND a.claimed_by IS NULL AND a.capability_prefix='' AND a.cancel_requested_at IS NULL AND a.ready_at>?`

const futureClaimTrigger = `a.status='pending' AND a.claimed_by IS NULL AND a.capability_prefix='' AND a.cancel_requested_at IS NULL AND a.available_at>? AND ((? AND a.unit_kind='trigger') OR (? AND a.unit_kind='plan'))`

// Future ready times are absent from the heads selected at the search clock.
func nextTeamClaimAvailabilityTx(ctx context.Context, tx *storeTx, team Team, kinds []capability.UnitKind, now int64) error {
	if slices.Contains(kinds, capability.UnitNode) {
		if err := scanClaimWake(ctx, tx.QueryRowContext(ctx, `SELECT MIN(a.ready_at) FROM nodes a WHERE a.team=? AND `+futureClaimNode, team, now)); err != nil {
			return err
		}
	}
	trigger, plan := slices.Contains(kinds, capability.UnitTrigger), slices.Contains(kinds, capability.UnitPlan)
	if !trigger && !plan {
		return nil
	}
	return scanClaimWake(ctx, tx.QueryRowContext(ctx, `SELECT MIN(a.available_at) FROM triggers a WHERE a.team=? AND `+futureClaimTrigger, team, now, trigger, plan))
}

func (o *Operator) nextCloudClaimAvailabilityTx(ctx context.Context, tx *storeTx, kinds []capability.UnitKind, now int64) error {
	if slices.Contains(kinds, capability.UnitNode) {
		if err := scanClaimWake(ctx, tx.QueryRowContext(ctx, `SELECT MIN(a.ready_at) FROM nodes a WHERE `+futureClaimNode, now)); err != nil {
			return err
		}
	}
	if !slices.Contains(kinds, capability.UnitPlan) {
		return nil
	}
	return scanClaimWake(ctx, tx.QueryRowContext(ctx, `SELECT MIN(a.available_at) FROM triggers a WHERE `+futureClaimTrigger, now, false, true))
}
