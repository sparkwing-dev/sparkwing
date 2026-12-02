package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestOnlyClock sets the replica clock without changing database time.
func (s *Store) TestOnlyClock(now time.Time) {
	s.clock = func() time.Time { return now }
	s.pinnedClock = nil
}

// TestOnlyUnitDemand seeds a real claim fixture for either SQL dialect.
func (s *Store) TestOnlyUnitDemand(t *testing.T) UnitDemand {
	t.Helper()
	for _, team := range []string{"a", "b"} {
		if _, err := s.exec(t.Context(), `INSERT INTO teams(name,created_at,updated_at) VALUES (?,1,1) ON CONFLICT(name) DO NOTHING`, team); err != nil {
			t.Fatal(err)
		}
	}
	_, demand := unitClaimFixtureStore(t, s)
	return demand
}

// TestOnlyDatabaseTime reads the authoritative clock used by leases.
func (s *Store) TestOnlyDatabaseTime(ctx context.Context) (time.Time, error) {
	return s.databaseNow(ctx)
}

// TestOnlyLockedRunClock exercises the folded clock on a locked PostgreSQL row.
func (s *Store) TestOnlyLockedRunClock(ctx context.Context, team Team, runID string) (time.Time, error) {
	if !s.usesPostgresClock() {
		return time.Time{}, errors.New("folded clock probe requires the real PostgreSQL clock")
	}
	return inTxResult(ctx, s, func(tx *storeTx) (time.Time, error) {
		var now time.Time
		var id string
		err := tx.queryRowWithClock(ctx, &now, `SELECT id FROM runs WHERE team=? AND id=?`+tx.forUpdate(), team, runID).Scan(&id)
		return now, err
	})
}
