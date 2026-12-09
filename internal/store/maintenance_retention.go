package store

import (
	"context"
	"fmt"
	"math"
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

// MaxRetentionDays is the largest whole-day interval representable as a time.Duration.
const MaxRetentionDays = math.MaxInt64 / int64(24*time.Hour)

func retentionBoundary(now time.Time, days int64) (time.Time, error) {
	if days > MaxRetentionDays {
		return time.Time{}, fmt.Errorf("retention duration overflows")
	}
	return now.Add(-time.Duration(days) * 24 * time.Hour), nil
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

const capabilityRetentionDeadlineSQL = `CASE WHEN revoked_at IS NULL OR expires_at < revoked_at THEN expires_at ELSE revoked_at END`

func (op *Operator) deleteRetentionCapabilitiesTx(ctx context.Context, tx *storeTx, cutoff time.Time, limit int) (int64, error) {
	var indexHint string
	if tx.dialect == DialectSQLite {
		// perf: sort a bounded set of due keys. A larger backlog is cheaper to read in deletion order.
		const batches = 8
		probe := batches * min(limit, math.MaxInt/batches)
		var large bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM capabilities INDEXED BY idx_capabilities_retention
WHERE (`+capabilityRetentionDeadlineSQL+`) <= ? LIMIT 1 OFFSET ?)`, cutoff.UnixNano(), probe).Scan(&large); err != nil {
			return 0, err
		}
		indexHint = " INDEXED BY idx_capabilities_retention"
		if large {
			indexHint = " INDEXED BY idx_capabilities_retention_prefix"
		}
	}
	res, err := tx.execContext(ctx, `DELETE FROM capabilities WHERE prefix IN (SELECT c.prefix FROM capabilities c`+indexHint+`
WHERE (`+capabilityRetentionDeadlineSQL+`) <= ? AND NOT EXISTS (SELECT 1 FROM capabilities child WHERE child.parent_kind = 'capability' AND child.parent_id = c.prefix)
ORDER BY c.prefix LIMIT ?)`, cutoff.UnixNano(), limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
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
