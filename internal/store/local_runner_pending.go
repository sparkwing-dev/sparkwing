package store

import (
	"context"
	"time"
)

// PendingLocalTriggers reads the pending trigger queue without taking a write transaction.
func (o *Operator) PendingLocalTriggers(ctx context.Context, now time.Time) (_ map[string]time.Time, err error) {
	tx, err := o.s.beginCommittedReadTx(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackUnlessDone(tx, &err)
	rows, err := tx.queryContext(ctx, `SELECT id, available_at FROM triggers
		WHERE team=? AND unit_kind='trigger' AND status='pending' AND claimed_by IS NULL
		AND capability_prefix='' AND cancel_requested_at IS NULL AND available_at<=?`, DefaultTeam, now.UnixNano())
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	pending := make(map[string]time.Time)
	for rows.Next() {
		var id string
		var available int64
		if err := rows.Scan(&id, &available); err != nil {
			return nil, err
		}
		pending[id] = time.Unix(0, available)
	}
	return pending, rows.Err()
}
