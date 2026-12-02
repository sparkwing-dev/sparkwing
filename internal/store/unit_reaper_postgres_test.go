package store_test

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresReaperClockAtLeaseExpiry(t *testing.T) {
	now := time.Now().UTC()
	st := storetest.NewPostgres(t).Open(t, store.WithTestWallClock(func() time.Time { return now }))
	tenantFor(t, st, "a")
	seedExpiredUnitNode(t, st, "a", "run", 1, 0)
	expires := now.Add(time.Nanosecond)
	if _, err := st.DB().ExecContext(t.Context(), `UPDATE nodes SET lease_expires_at=$1`, expires.UnixNano()); err != nil {
		t.Fatal(err)
	}
	for _, wall := range []time.Time{now, now.Add(-time.Hour)} {
		now = wall
		reaped, err := st.AsOperator().ReapUnits(t.Context(), 1)
		if err != nil || len(reaped) != 0 {
			t.Fatalf("reaped before expiry at %s: %+v, %v", wall, reaped, err)
		}
	}
	now = expires
	reaped, err := st.AsOperator().ReapUnits(t.Context(), 1)
	if err != nil || len(reaped) != 1 || !reaped[0].Requeued {
		t.Fatalf("reap at expiry: %+v, %v", reaped, err)
	}
	now = expires.Add(-time.Hour)
	if got, err := st.LogUploadNow(t.Context()); err != nil || !got.Equal(expires) {
		t.Fatalf("clock after backward step: %v, %v, want %v", got, err, expires)
	}
}

func TestPostgresLeaseExpiresWhileRenewalWaitsForRun(t *testing.T) {
	var wall atomic.Int64
	wall.Store(time.Now().UnixNano())
	st := storetest.NewPostgres(t).Open(t, store.WithTestWallClock(func() time.Time {
		return time.Unix(0, wall.Load())
	}))
	demand := st.TestOnlyUnitDemand(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	claim, err := st.AsOperator().ClaimUnit(ctx, demand)
	if err != nil {
		t.Fatal(err)
	}
	b := blockRun(t, ctx, st)
	b.start(func() error {
		_, err := st.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, false)
		return err
	})
	b.waitBlocked(1)
	wall.Store(claim.Award.LeaseExpiresAt.UnixNano())
	if err := b.tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-b.done; err == nil {
		t.Fatal("renewal extended a lease that expired while waiting for the run lock")
	}
	var expires int64
	if err := st.DB().QueryRowContext(ctx, `SELECT lease_expires_at FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`).Scan(&expires); err != nil || expires != wall.Load() {
		t.Fatalf("lease after refused renewal: %d, %v, want %d", expires, err, wall.Load())
	}
}

func TestPostgresUnitReaperLocksRunBeforeNode(t *testing.T) {
	st := storetest.NewPostgres(t).Open(t)
	tenantFor(t, st, "acme")
	seedExpiredUnitNode(t, st, "acme", "run", 1, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db := st.DB()
	report, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = report.Rollback() }()
	if _, err := report.ExecContext(ctx, `SELECT id FROM runs WHERE team='acme' AND id='run' FOR NO KEY UPDATE`); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := report.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var reaped []store.ReapedUnit
	var reapErr error
	go func() {
		reaped, reapErr = st.AsOperator().ReapUnits(ctx, 1)
		close(done)
	}()
	defer func() { cancel(); _ = report.Rollback(); <-done }()
	for blocked := 0; blocked == 0; {
		select {
		case <-done:
			t.Fatalf("reaper finished while the run was held: %v", reapErr)
		default:
		}
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		runtime.Gosched()
	}
	if _, err := report.ExecContext(ctx, `SELECT 1 FROM nodes WHERE team='acme' AND run_id='run' AND node_id='job' FOR UPDATE NOWAIT`); err != nil {
		t.Fatalf("reaper holds node while waiting for run: %v", err)
	}
	if _, err := report.ExecContext(ctx, `UPDATE nodes SET lease_expires_at=(extract(epoch FROM clock_timestamp()+interval '1 minute')*1000000000)::bigint WHERE team='acme' AND run_id='run'`); err != nil {
		t.Fatal(err)
	}
	if err := report.Commit(); err != nil {
		t.Fatal(err)
	}
	<-done
	if reapErr != nil || len(reaped) != 0 {
		t.Fatalf("reaped a lease renewed while waiting for the run lock: %+v, %v", reaped, reapErr)
	}
}
