package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
)

// safety: unit leases combine authority, funding and durable stop deadlines here;
// capacity writers use leaseBound with their unit lease and stop deadline too.
func leaseBoundTx(ctx context.Context, tx *storeTx, prefix string, now time.Time, funded ...time.Time) (time.Time, error) {
	c, err := loadCapabilityTx(ctx, tx, prefix)
	if err != nil {
		return time.Time{}, err
	}
	drain, err := cancelDrainTx(ctx, tx, Team(c.Team), c.Binding.RunID, c.Binding.NodeID)
	if err != nil {
		return time.Time{}, err
	}
	return leaseBound(now, append(funded, drain, deref(c.ExpiresAt), deref(c.Binding.Deadline), deref(c.RevokedAt))...)
}

// safety: an absent bound leaves the default lease, and expired authority cannot be renewed.
func leaseBound(now time.Time, bounds ...time.Time) (time.Time, error) {
	expiry := now.Add(limits.DefaultLease)
	for _, bound := range bounds {
		if !bound.IsZero() && bound.Before(expiry) {
			expiry = bound
		}
	}
	if !expiry.After(now) {
		return time.Time{}, holderRefusal()
	}
	return expiry, nil
}

// safety: a funded award is bounded by when its paid seconds run out if it executes from now on, counting the time it
// ran rather than the billing minimum the payment also covers. A refusal can shorten that horizon to its durable
// drain deadline. Work that is not metered has no funded bound.
func fundedBoundTx(ctx context.Context, tx *storeTx, team Team, unit UnitRef, generation int64, now time.Time) (time.Time, error) {
	a, err := unitBillingAwardTx(ctx, tx, team, unit, generation)
	if err != nil {
		return time.Time{}, err
	}
	return fundedAwardBoundTx(ctx, tx, a, now)
}

func fundedAwardBoundTx(ctx context.Context, tx *storeTx, a *billingAward, now time.Time) (time.Time, error) {
	if a == nil || !a.provenance.Metered {
		return time.Time{}, nil
	}
	if a.settled.Valid {
		if a.drain.Valid {
			return time.Unix(0, a.drain.Int64).UTC(), nil
		}
		return time.Time{}, nil
	}
	intervals, err := readBillingIntervalsTx(ctx, tx, *a, now, false)
	if err != nil {
		return time.Time{}, err
	}
	_, paid, err := paidBillingTx(ctx, tx, *a)
	if err != nil {
		return time.Time{}, err
	}
	horizon := prepaidEnd(intervals, now, paid)
	if a.drain.Valid && a.drain.Int64 < horizon.UnixNano() {
		horizon = time.Unix(0, a.drain.Int64).UTC()
	}
	return horizon, nil
}

// prepaidEnd is when the paid seconds run out for work whose billed intervals through now are intervals.
func prepaidEnd(intervals []capability.BillableInterval, now time.Time, paidSeconds int64) time.Time {
	horizon := now.Add(time.Duration(paidSeconds) * time.Second)
	for _, interval := range intervals {
		horizon = horizon.Add(-interval.End.Sub(interval.Start))
	}
	return horizon
}

// prepaidEndTx is prepaidEnd for award a's persisted intervals.
func prepaidEndTx(ctx context.Context, tx *storeTx, a billingAward, now time.Time, paidSeconds int64) (time.Time, error) {
	intervals, err := readBillingIntervalsTx(ctx, tx, a, now, false)
	return prepaidEnd(intervals, now, paidSeconds), err
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

const cancelDrainSources = `SELECT drain_deadline_at AS deadline FROM runs WHERE team=? AND id=?
 UNION ALL SELECT drain_deadline_at FROM triggers WHERE team=? AND id=?
 UNION ALL SELECT drain_deadline_at FROM nodes WHERE team=? AND run_id=? AND node_id=`

func cancelDrainTx(ctx context.Context, tx *storeTx, team Team, runID, nodeID string) (time.Time, error) {
	return scanCancelDrain(tx.QueryRowContext(ctx, cancelDrainQuery(), team, runID, team, runID, team, runID, nodeID))
}

func cancelDrainQuery() string {
	return `SELECT MIN(deadline) FROM (` + cancelDrainSources + `?) drains`
}

func scanCancelDrain(row rowScanner) (time.Time, error) {
	var deadline sql.NullInt64
	err := row.Scan(&deadline)
	if err != nil || !deadline.Valid {
		return time.Time{}, err
	}
	return time.Unix(0, deadline.Int64).UTC(), nil
}

// Existing leases must obey cancellation even if the holder never renews again.
func clampRunLeasesTx(ctx context.Context, tx *storeTx, team Team, runID, nodeID string) error {
	tx.noteRunChange(team, runID)
	for _, table := range []string{"nodes", "triggers", "eval_units", "concurrency_holders", "concurrency_waiters"} {
		if nodeID != "" && table == "triggers" {
			continue
		}
		runColumn, nodeColumn := "run_id", "node_id"
		if table == "triggers" {
			runColumn, nodeColumn = "id", "''"
		}
		if table == "eval_units" {
			nodeColumn = "source_node_id"
		}
		if table != "triggers" {
			nodeColumn = "leased." + nodeColumn
		}
		_, err := tx.execContext(ctx, `UPDATE `+table+` AS leased SET lease_expires_at=(
 SELECT MIN(deadline) FROM (
 SELECT leased.lease_expires_at AS deadline
 UNION ALL `+cancelDrainSources+nodeColumn+`
 ) bounds) WHERE team=? AND `+runColumn+`=? AND lease_expires_at IS NOT NULL AND (?='' OR `+nodeColumn+`=?)`, team, runID, team, runID, team, runID, team, runID, nodeID, nodeID)
		if err != nil {
			return err
		}
	}
	return nil
}

func clampStoppedAwardTx(ctx context.Context, tx *storeTx, award billingAward, unit UnitRef, now time.Time) error {
	// safety: another controller can persist compute later than this controller's clock sample.
	var latest int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(CASE WHEN finished_at>charged_through THEN finished_at ELSE charged_through END),0)
 FROM billable_intervals WHERE team=? AND reservation_id=?`, award.team, award.provenance.ReservationID).Scan(&latest); err != nil {
		return err
	}
	expiry := max(now.UnixNano(), latest)
	if err := shortenUnitLeaseTx(ctx, tx, award.team, unit, award.generation, expiry); err != nil {
		return err
	}
	if err := lockBoundCapacityTx(ctx, tx, award.team, award.run, award.node, false); err != nil {
		return err
	}
	for _, query := range []string{
		`UPDATE concurrency_holders SET lease_expires_at=? WHERE team=? AND run_id=? AND node_id=? AND lease_expires_at>?`,
		`UPDATE concurrency_waiters SET lease_expires_at=? WHERE team=? AND run_id=? AND node_id=? AND lease_expires_at>?`,
	} {
		if _, err := tx.execContext(ctx, query, expiry, award.team, award.run, award.node, expiry); err != nil {
			return err
		}
	}
	return nil
}

func shortenUnitLeaseTx(ctx context.Context, tx *storeTx, team Team, unit UnitRef, generation, expiry int64) error {
	tx.noteRunChange(team, string(unit.RunID))
	query := `UPDATE triggers SET lease_expires_at=? WHERE team=? AND lease_expires_at>? AND id=? AND generation=?`
	args := []any{expiry, team, expiry, unit.RunID, generation}
	switch unit.Kind {
	case capability.UnitNode:
		query = `UPDATE nodes SET lease_expires_at=? WHERE team=? AND lease_expires_at>? AND run_id=? AND generation=? AND node_id=?`
		args = append(args, unit.NodeID)
	case capability.UnitEval:
		query = `UPDATE eval_units SET lease_expires_at=? WHERE team=? AND lease_expires_at>? AND run_id=? AND generation=? AND source_node_id=? AND source_generation=?`
		args = append(args, unit.NodeID, unit.SourceGeneration)
	}
	_, err := tx.execContext(ctx, query, args...)
	return err
}
