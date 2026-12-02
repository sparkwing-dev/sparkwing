package store

import (
	"context"
	"testing"
	"time"
)

// ReadClaimQueueDeadlineForTest traces only the timed lookup, after the
// normal search inputs have been gathered in the same snapshot.
func (s *Store) ReadClaimQueueDeadlineForTest(t *testing.T, demand UnitDemand, trace *StatementTrace) (time.Time, string, []any) {
	t.Helper()
	tx, err := s.beginSnapshotReadTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	q := claimSQL{}
	if err := claimInputsTx(t.Context(), tx, demand, demand.Kinds, &q); err != nil {
		t.Fatal(err)
	}
	now := tx.now(t.Context())
	wake := claimWakeDeadline{searched: now, until: now.Add(10 * time.Second)}
	query, args, err := claimQueueDeadlineSQL(&q, demand, wake.until)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), claimWakeKey{}, &wake)
	trace.Take()
	trace.Enabled.Store(true)
	defer trace.Enabled.Store(false)
	if err := nextClaimQueueDeadlineTx(ctx, tx, &q, demand, wake.until); err != nil {
		t.Fatal(err)
	}
	return wake.next, rewritePh(tx.dialect, query), args
}
