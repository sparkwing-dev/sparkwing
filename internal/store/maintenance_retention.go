package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"
)

func (o *Operator) maintainRetention(ctx context.Context, request RetentionRequest) (RetentionResult, error) {
	var result RetentionResult
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		result, err = tx.operator.maintainRetentionTx(ctx, tx, request)
		return err
	})
	if err != nil {
		return RetentionResult{}, err
	}
	return result, nil
}

func (op *Operator) maintainRetentionTx(ctx context.Context, tx *storeTx, request RetentionRequest) (RetentionResult, error) {
	if request.Limit <= 0 {
		return RetentionResult{}, fmt.Errorf("retention limit must be positive")
	}

	now := tx.now(ctx)
	runDays, err := numericSettingTx(ctx, tx, "operator.run_retention_days", 0)
	if err != nil {
		return RetentionResult{}, err
	}
	metricDays, err := numericSettingTx(ctx, tx, "operator.node_metric_retention_days", 0)
	if err != nil {
		return RetentionResult{}, err
	}
	var result RetentionResult
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pipeline_success_pins`).Scan(&result.PinnedRuns); err != nil {
		return RetentionResult{}, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM blob_records b JOIN pipeline_success_pins p ON p.team = b.team AND p.run_id = b.run_id WHERE b.kind = 'output'`).Scan(&result.PinnedOutputs); err != nil {
		return RetentionResult{}, err
	}
	if metricDays > 0 {
		cutoff, err := retentionBoundary(now, metricDays)
		if err != nil {
			return RetentionResult{}, err
		}
		result.Metrics, err = tx.operator.deleteRetentionMetricsTx(ctx, tx, cutoff, request.Limit)
		if err != nil {
			return RetentionResult{}, err
		}
	}
	if runDays > 0 {
		cutoff, err := retentionBoundary(now, runDays)
		if err != nil {
			return RetentionResult{}, err
		}
		result.Runs, result.ReleasedBytes, err = tx.operator.deleteRetentionRunsTx(ctx, tx, cutoff, request.Limit)
		if err != nil {
			return RetentionResult{}, err
		}
	}
	result.Records, err = tx.operator.deleteRetentionRecordsTx(ctx, tx, now, request.Limit)
	if err != nil {
		return RetentionResult{}, err
	}
	result.Capabilities, err = tx.operator.deleteRetentionCapabilitiesTx(ctx, tx, now.Add(-7*24*time.Hour), request.Limit)
	if err != nil {
		return RetentionResult{}, err
	}
	result.Effects, err = tx.operator.deleteRetentionEffectsTx(ctx, tx, now.Add(-7*24*time.Hour), request.Limit)
	if err != nil {
		return RetentionResult{}, err
	}
	res, err := tx.execContext(ctx, `DELETE FROM audit_events WHERE id IN
(SELECT id FROM audit_events WHERE recorded_at < `+auditRetentionCutoffSQL(tx.dialect)+` ORDER BY recorded_at,id LIMIT ?)`, request.Limit)
	if err != nil {
		return RetentionResult{}, err
	}
	result.AuditEvents, err = res.RowsAffected()
	if err != nil {
		return RetentionResult{}, err
	}
	if err := tx.operator.deleteRetentionIdentityTx(ctx, tx, now, request.Limit, &result); err != nil {
		return RetentionResult{}, err
	}
	return result, nil
}

const maxRetentionDays = math.MaxInt64 / int64(24*time.Hour)

func retentionBoundary(now time.Time, days int64) (time.Time, error) {
	if days > maxRetentionDays {
		return time.Time{}, fmt.Errorf("retention duration overflows")
	}
	return now.Add(-time.Duration(days) * 24 * time.Hour), nil
}

type retentionRun struct {
	team  Team
	id    string
	bytes int64
}

// deleteRetentionRunsTx keeps a run while it still has counted log slots: deleting the run would stop counting log
// objects Sparkwing has not deleted, so the run waits for the log expiry pass to delete them first.
func (op *Operator) deleteRetentionRunsTx(ctx context.Context, tx *storeTx, cutoff time.Time, limit int) (int64, int64, error) {
	rows, err := tx.queryContext(ctx, `SELECT r.team,r.id,COALESCE(c.event_bytes,0) FROM runs r
LEFT JOIN run_event_counters c ON c.team=r.team AND c.run_id=r.id WHERE r.finished_at < ?
AND NOT EXISTS (SELECT 1 FROM pipeline_success_pins p WHERE p.team = r.team AND p.run_id = r.id)
AND NOT EXISTS (SELECT 1 FROM run_effects e WHERE e.team = r.team AND e.run_id = r.id AND e.delivered_rev < e.desired_rev)
AND NOT EXISTS (SELECT 1 FROM log_slots l WHERE l.team = r.team AND l.run_id = r.id)
ORDER BY r.finished_at,r.team,r.id LIMIT ?`, cutoff.UnixNano(), limit)
	if err != nil {
		return 0, 0, err
	}
	var runs []retentionRun
	for rows.Next() {
		var run retentionRun
		if err := rows.Scan(&run.team, &run.id, &run.bytes); err != nil {
			return 0, 0, errors.Join(err, rows.Close())
		}
		runs = append(runs, run)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, 0, err
	}
	var count, released int64
	var teams []Team
	for _, run := range runs {
		res, err := tx.execContext(ctx, `DELETE FROM runs WHERE team = ? AND id = ? AND finished_at < ? AND NOT EXISTS (SELECT 1 FROM pipeline_success_pins p WHERE p.team = runs.team AND p.run_id = runs.id) AND NOT EXISTS (SELECT 1 FROM run_effects e WHERE e.team = runs.team AND e.run_id = runs.id AND e.delivered_rev < e.desired_rev) AND NOT EXISTS (SELECT 1 FROM log_slots l WHERE l.team = runs.team AND l.run_id = runs.id)`, run.team, run.id, cutoff.UnixNano())
		if err != nil {
			return 0, 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
		count += n
		released += n * run.bytes
		if n > 0 && !slices.Contains(teams, run.team) {
			teams = append(teams, run.team)
		}
	}
	slices.Sort(teams)
	for _, team := range teams {
		if _, err := tx.execContext(ctx, `DELETE FROM claim_contexts WHERE team=? AND id NOT IN (SELECT claim_context FROM nodes WHERE team=? UNION SELECT claim_context FROM triggers WHERE team=?)`, team, team, team); err != nil {
			return 0, 0, err
		}
		if _, err := tx.execContext(ctx, `DELETE FROM claim_requirements WHERE team=? AND id NOT IN (SELECT claim_requirements FROM nodes WHERE team=? UNION SELECT claim_requirements FROM triggers WHERE team=?)`, team, team, team); err != nil {
			return 0, 0, err
		}
	}
	return count, released, nil
}

func (op *Operator) deleteRetentionMetricsTx(ctx context.Context, tx *storeTx, cutoff time.Time, limit int) (int64, error) {
	res, err := tx.execContext(ctx, `DELETE FROM node_metrics WHERE (team,run_id,node_id,ts) IN
(SELECT team,run_id,node_id,ts FROM node_metrics WHERE ts < ? ORDER BY ts,team,run_id,node_id LIMIT ?)`, cutoff.UnixNano(), limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (op *Operator) deleteRetentionRecordsTx(ctx context.Context, tx *storeTx, now time.Time, limit int) (int64, error) {
	res, err := tx.execContext(ctx, `DELETE FROM blob_records WHERE (team,kind,scope,name) IN
(SELECT b.team,b.kind,b.scope,b.name FROM blob_records b WHERE
((b.expires_at IS NOT NULL AND b.expires_at <= ?) OR (b.kind = 'output' AND b.created_at < ?))
AND NOT EXISTS (SELECT 1 FROM pipeline_success_pins p WHERE p.team = b.team AND p.run_id = b.run_id AND b.kind = 'output')
ORDER BY b.created_at,b.team,b.kind,b.scope,b.name LIMIT ?)`, now.UnixNano(), now.Add(-30*24*time.Hour).UnixNano(), limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (op *Operator) deleteRetentionCapabilitiesTx(ctx context.Context, tx *storeTx, cutoff time.Time, limit int) (int64, error) {
	res, err := tx.execContext(ctx, `DELETE FROM capabilities WHERE prefix IN (SELECT c.prefix FROM capabilities c
WHERE ((c.expires_at IS NOT NULL AND c.expires_at <= ?) OR (c.revoked_at IS NOT NULL AND c.revoked_at <= ?))
AND NOT EXISTS (SELECT 1 FROM capabilities child WHERE child.parent_kind = 'capability' AND child.parent_id = c.prefix)
ORDER BY c.prefix LIMIT ?)`, cutoff.UnixNano(), cutoff.UnixNano(), limit)
	if err != nil {
		return 0, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (op *Operator) deleteRetentionEffectsTx(ctx context.Context, tx *storeTx, cutoff time.Time, limit int) (int64, error) {
	res, err := tx.execContext(ctx, `DELETE FROM run_effects WHERE (team,run_id,effect) IN
(SELECT e.team,e.run_id,e.effect FROM run_effects e JOIN runs r ON r.team = e.team AND r.id = e.run_id
WHERE r.finished_at IS NOT NULL AND e.delivered_rev = e.desired_rev AND e.delivered_at <= ?
ORDER BY e.delivered_at,e.team,e.run_id,e.effect LIMIT ?)`, cutoff.UnixNano(), limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
