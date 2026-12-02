package store

import (
	"context"
	"sync/atomic"
	"time"
)

// ControllerQuiescence tracks one local SQLite reconciliation loop. A change in
// the store or the expiry of a renewal window requires the ordinary full sweep.
type ControllerQuiescence struct {
	stamp     controllerStoreStamp
	checkedAt time.Time
	wait      time.Duration
}

type controllerStoreStamp struct {
	connection uint64
	version    int64
	writes     uint64
}

type controllerWriteStamp struct {
	enabled   atomic.Bool
	committed atomic.Uint64
	pending   atomic.Int64
}

type quiescencePassKey struct{}

type quiescencePass struct {
	renewals  uint64
	retry     bool
	decisions bool
	expires   time.Time
}

func quiescencePassFrom(ctx context.Context) *quiescencePass {
	if ctx == nil {
		return nil
	}
	pass, _ := ctx.Value(quiescencePassKey{}).(*quiescencePass)
	return pass
}

func (p *quiescencePass) lease(expires time.Time) {
	if p != nil && (p.expires.IsZero() || expires.Before(p.expires)) {
		p.expires = expires
	}
}

func (p *quiescencePass) retryNextTick() {
	if p != nil {
		p.retry = true
	}
}

// Sweep leaves every visit and its locks in the full reconciliation path.
// Grouped admission and unsettled graph work keep the ordinary polling cadence.
func (g *ControllerQuiescence) Sweep(ctx context.Context, s *Store, interval time.Duration, sweep func(context.Context) error) error {
	if s.dialect != DialectSQLite || s.conn != nil || s.db.Stats().MaxOpenConnections != 1 {
		return sweep(ctx)
	}
	// safety: any transaction that predates tracking has to return SQLite's
	// only connection before the first probe can observe the store.
	if !s.controllerWrites.enabled.Load() {
		s.controllerWrites.enabled.Store(true)
	}
	before, started, ok := s.quiescenceProbe(ctx)
	if !ok {
		*g = ControllerQuiescence{}
		return sweep(ctx)
	}
	if g.stamp == before && (g.checkedAt.IsZero() || started.Sub(g.checkedAt) < g.wait) {
		return nil
	}
	*g = ControllerQuiescence{}
	var pass quiescencePass
	if err := sweep(context.WithValue(ctx, quiescencePassKey{}, &pass)); err != nil {
		return err
	}
	if pass.retry || pass.decisions {
		return nil
	}
	after, finished, ok := s.quiescenceProbe(ctx)
	before.writes += pass.renewals
	if !ok || before != after {
		return nil
	}
	g.stamp = after
	if !pass.expires.IsZero() {
		g.checkedAt = finished
		g.wait = controllerRenewalWait(pass.expires.Sub(finished), finished.Sub(started), interval)
	}
	return nil
}

// safety: renew after about half the remaining lease, with one
// sweep plus one tick left before expiry. The usual one-minute admission lease
// therefore has about 30–60 seconds left after a crash. Live job leases, funding,
// and drain can bound an individual reservation differently.
func controllerRenewalWait(remaining, sweep, interval time.Duration) time.Duration {
	const cadence = min(defaultConcurrencyLease, controllerOwnedHorizon) / 2
	lead := max(remaining/2, sweep+interval)
	return max(min(cadence, remaining-lead), 0)
}

// safety: data_version is comparable only on the same connection. The SQLite writer
// counter covers commits on that connection, which do not change data_version.
func (s *Store) quiescenceProbe(ctx context.Context) (stamp controllerStoreStamp, checkedAt time.Time, ok bool) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return stamp, time.Time{}, false
	}
	defer func() {
		if err := conn.Close(); err != nil {
			ok = false
		}
	}()
	if err := conn.Raw(func(raw any) error {
		if sqlite, ok := raw.(interface{ controllerConnectionID() uint64 }); ok {
			stamp.connection = sqlite.controllerConnectionID()
		}
		return nil
	}); err != nil || stamp.connection == 0 {
		return controllerStoreStamp{}, time.Time{}, false
	}
	var ns int64
	err = conn.QueryRowContext(ctx, `SELECT data_version,(`+databaseTimeSQL(DialectSQLite)+`) FROM pragma_data_version`).Scan(&stamp.version, &ns)
	// safety: database/sql can return a connection before Commit publishes its generation.
	// Check pending before reading the generation while still holding the connection.
	if err != nil || s.controllerWrites.pending.Load() != 0 {
		return controllerStoreStamp{}, time.Time{}, false
	}
	stamp.writes = s.controllerWrites.committed.Load()
	switch {
	case s.pinnedClock != nil:
		return stamp, s.pinnedClock().UTC(), true
	case s.clock != nil:
		return stamp, s.now(), true
	case s.wallClock != nil:
		return stamp, s.monotonic(s.wallClock().UTC()), true
	default:
		return stamp, s.monotonic(time.Unix(0, ns).UTC()), true
	}
}
