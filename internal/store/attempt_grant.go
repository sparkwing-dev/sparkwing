package store

import (
	"context"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// StartAttemptAtGrant moves the start of a job's current attempt forward to the time its machine granted capacity.
// An early memo check starts the attempt before that grant. An attempt that started after the grant, or finished by
// it, keeps its times, so a late or repeated call is safe.
func (t *Tenant) StartAttemptAtGrant(ctx context.Context, ref runspec.NodeRef, granted time.Time) error {
	return t.s.inTx(ctx, func(tx *storeTx) error {
		if err := lockStateRunTx(ctx, tx, t.team, string(ref.RunID)); err != nil {
			return err
		}
		at := granted.UnixNano()
		result, err := tx.execContext(ctx, `UPDATE nodes SET started_at=? WHERE team=? AND run_id=? AND node_id=? AND started_at<? AND (finished_at IS NULL OR finished_at>?)`, at, t.team, ref.RunID, ref.NodeID, at, at)
		if err != nil {
			return err
		}
		moved, err := result.RowsAffected()
		if err != nil || moved == 0 {
			return err
		}
		tx.noteRunChange(t.team, string(ref.RunID))
		_, err = tx.execContext(ctx, `UPDATE node_attempts SET started_at=? WHERE team=? AND run_id=? AND node_id=? AND attempt=(SELECT attempt FROM nodes WHERE team=? AND run_id=? AND node_id=?)`, at, t.team, ref.RunID, ref.NodeID, t.team, ref.RunID, ref.NodeID)
		return err
	})
}
