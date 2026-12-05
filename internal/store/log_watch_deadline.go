package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/limits"
)

// LogWatchDeadline returns the snapshot clock and the next time a stream can become abandoned.
// A zero deadline means visible streams depend on commits; a deadline at or before now means
// a stream already passed its abandonment boundary. An unbounded result asks callers to poll.
func (t *Tenant) LogWatchDeadline(ctx context.Context, run string) (now, deadline time.Time, bounded bool, err error) {
	if t.s.dialect != DialectSQLite {
		return now, deadline, false, nil
	}
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return now, deadline, false, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginSnapshotReadTx.
	now = tx.now(ctx)
	var ns sql.NullInt64
	err = tx.QueryRowContext(ctx, logWatchDeadlineSQL, int64(limits.LogSealGrace+time.Millisecond), int64(limits.LogSealGrace), int64(limits.LogSealGrace), t.team, run).Scan(&ns)
	if err != nil {
		return now, deadline, false, err
	}
	if ns.Valid {
		deadline = time.Unix(0, ns.Int64).UTC()
	}
	return now, deadline, true, tx.Commit() //nolint:contextcheck // Commit uses the context captured by beginSnapshotReadTx.
}

const logWatchDeadlineSQL = `SELECT MIN(CASE
  WHEN l.subject_kind='job_attempt' THEN a.finished_at + ?
  WHEN l.unit_kind='eval' THEN MAX(
      CASE WHEN n.generation=l.source_generation AND e.status IN ('claimed','running') THEN COALESCE(e.lease_expires_at,0) ELSE 0 END,
      CASE WHEN n.generation=l.source_generation THEN COALESCE(e.finished_at + ?,0) ELSE 0 END)
  ELSE MAX(
      CASE WHEN t.status IN ('claimed','running') THEN COALESCE(t.lease_expires_at,0) ELSE 0 END,
      COALESCE(t.finished_at + ?,0))
END)
FROM log_streams l
JOIN runs r ON r.team=l.team AND r.id=l.run_id
LEFT JOIN node_attempts a ON a.team=l.team AND a.run_id=l.run_id AND a.node_id=l.node_id AND a.attempt=l.attempt AND a.generation=l.generation
LEFT JOIN triggers t ON t.team=l.team AND t.id=l.run_id AND t.unit_kind=l.unit_kind AND t.generation=l.generation
LEFT JOIN eval_units e ON e.team=l.team AND e.run_id=l.run_id AND e.source_node_id=l.source_node_id AND e.source_generation=l.source_generation AND e.generation=l.generation
LEFT JOIN nodes n ON n.team=l.team AND n.run_id=l.run_id AND n.node_id=l.source_node_id
WHERE l.team=? AND l.run_id=? AND l.sealed_at IS NULL AND r.intake_mode='execute'`
