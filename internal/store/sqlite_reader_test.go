package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	sqlite3 "modernc.org/sqlite/lib"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func pauseFirstStoreClock(s *Store) (<-chan struct{}, func()) {
	entered, resume := make(chan struct{}), make(chan struct{})
	var paused atomic.Bool
	s.pinnedClock = func() time.Time {
		now := s.clock()
		if paused.CompareAndSwap(false, true) {
			close(entered)
			<-resume
		}
		return now
	}
	return entered, sync.OnceFunc(func() { close(resume) })
}

func TestSQLiteClaimSearchAllowsAdmissionAndRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := newTestStore(t)
		rewriteSchemaExec(t, s.db, "INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1)")
		_, named := unitClaimFixtureStore(t, s)
		fundUnitClaim(t, s)
		now := s.clock()
		s.clock = func() time.Time { return now }
		queued := named
		queued.Target = nil
		queued.Kinds = []capability.UnitKind{capability.UnitNode}

		entered, unblock := pauseFirstStoreClock(s)
		defer unblock()
		search := make(chan error, 1)
		go func() {
			_, err := s.AsOperator().ClaimUnit(ctx, queued)
			search <- err
		}()
		<-entered
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, err := s.ForTeam(ctx, "a"); err != nil {
				t.Error(err)
				return
			}
			if err := s.SaveMachineAdmissionWithArrivals(ctx, []byte("{}"), map[string]uint64{"run": 7}); err != nil {
				t.Error(err)
				return
			}
			if first, err := s.MachineRunArrival(ctx, "run"); err != nil || first != 7 {
				t.Errorf("arrival during search = %d, %v", first, err)
			}
			claim, err := s.AsOperator().ClaimUnit(ctx, named)
			if err != nil {
				t.Error(err)
				return
			}
			now = now.Add(time.Second)
			beat, err := s.AsOperator().RenewUnit(ctx, claim.Award.CapabilityPrefix, false)
			if err != nil || !beat.ExpiresAt.After(claim.Award.LeaseExpiresAt) {
				t.Errorf("renewal during search = %v, %v", beat, err)
			}
			var heartbeat, expiry int64
			err = s.db.QueryRowContext(ctx, `SELECT last_heartbeat,lease_expires_at FROM nodes
WHERE team='a' AND run_id='run' AND node_id='job'`).Scan(&heartbeat, &expiry)
			if err != nil || heartbeat != now.UnixNano() || expiry != beat.ExpiresAt.UnixNano() {
				t.Errorf("stored renewal = %d, %d, %v", heartbeat, expiry, err)
			}
		}()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("claim search blocked a request lookup, admission or renewal")
		}
		unblock()
		if err := <-search; !errors.Is(err, ErrNotFound) {
			t.Errorf("queued claim after named award = %v, want no eligible work", err)
		}
	})
}

func TestSQLiteSnapshotReadsLastCommitDuringWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestStore(t)
		ctx := t.Context()
		const run = "snapshot"
		tenant, err := s.ForTeam(ctx, DefaultTeam)
		if err != nil {
			t.Fatal(err)
		}
		if err := tenant.TestOnlySeedRun(ctx, Run{RunSummary: runstate.RunSummary{ID: run, Pipeline: "ci", Status: "pending"}}); err != nil {
			t.Fatal(err)
		}
		writer, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Rollback() }()
		if _, err := writer.ExecContext(ctx, `UPDATE runs SET status='running' WHERE team=? AND id=?`, DefaultTeam, run); err != nil {
			t.Fatal(err)
		}
		type result struct {
			snapshot RunSnapshot
			err      error
		}
		done := make(chan result, 1)
		go func() {
			snapshot, err := tenant.ReadSnapshot(ctx, run)
			done <- result{snapshot, err}
		}()
		synctest.Wait()
		select {
		case read := <-done:
			if read.err != nil || read.snapshot.Run.State != runstate.RunPending {
				t.Errorf("snapshot during write = %q, %v", read.snapshot.Run.State, read.err)
			}
		default:
			t.Error("snapshot waited for the store's writer connection")
		}
		if err := writer.Commit(); err != nil {
			t.Fatal(err)
		}
		snapshot, err := tenant.ReadSnapshot(ctx, run)
		if err != nil || snapshot.Run.State != runstate.RunRunning {
			t.Fatalf("snapshot after commit = %q, %v", snapshot.Run.State, err)
		}
	})
}

func TestSQLiteWALReaderRejectsWrites(t *testing.T) {
	s := newTestStore(t)
	tx, err := s.beginCommittedReadTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	for _, statement := range []string{
		`UPDATE teams SET updated_at=updated_at+1 WHERE name='default'`,
		`CREATE TEMP TABLE write_probe (id INTEGER)`,
	} {
		_, err := tx.execContext(t.Context(), statement)
		var failure interface{ Code() int }
		if !errors.As(err, &failure) || failure.Code()&0xff != sqlite3.SQLITE_READONLY {
			t.Errorf("reader write = %v, want SQLITE_READONLY", err)
		}
	}
	if _, err := tx.execContext(t.Context(), `PRAGMA query_only=0`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.execContext(t.Context(), `UPDATE teams SET updated_at=updated_at+1 WHERE name='default'`)
	var failure interface{ Code() int }
	if !errors.As(err, &failure) || failure.Code()&0xff != sqlite3.SQLITE_READONLY {
		t.Errorf("reader write without query_only = %v, want SQLITE_READONLY", err)
	}
}

func TestSQLiteReaderQueuesAndCancellationReleasesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newTestStore(t)
		ctx := t.Context()
		tenant, err := s.ForTeam(ctx, DefaultTeam)
		if err != nil {
			t.Fatal(err)
		}
		s.clock = func() time.Time { return time.Unix(1_800_000_000, 0) }
		entered, unblock := pauseFirstStoreClock(s)
		defer unblock()
		readCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		first := make(chan error, 1)
		go func() {
			_, err := tenant.ReadSnapshot(readCtx, "missing")
			first <- err
		}()
		<-entered
		second := make(chan error, 1)
		go func() {
			_, err := tenant.ReadSnapshot(ctx, "missing")
			second <- err
		}()
		synctest.Wait()
		select {
		case err := <-second:
			t.Fatalf("second read bypassed the occupied reader: %v", err)
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-second:
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("read after cancellation = %v, want not found", err)
			}
		default:
			t.Error("cancelled read still held the connection")
		}
		unblock()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Errorf("first read = %v, want context canceled", err)
		}
	})
}

func TestSQLiteCloseWithActiveReadPreservesCommittedWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := filepath.Join(t.TempDir(), "state.db")
		s, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		read, err := s.beginCommittedReadTx(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer rollbackOrLog(read)
		if err := s.inTx(ctx, func(writer *storeTx) error { return registerTeamTx(ctx, writer, "new-team") }); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := read.QueryRowContext(ctx, `SELECT COUNT(*) FROM teams WHERE name=?`, "new-team").Scan(&count); err != nil || count != 0 {
			t.Fatalf("read in flight at close saw %d new teams: %v", count, err)
		}
		if err := read.Rollback(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = reopened.Close() }()
		if _, err := reopened.ForTeam(ctx, "new-team"); err != nil {
			t.Fatalf("read committed write after reopen: %v", err)
		}
	})
}

func TestSQLiteNonWALUsesSingleConnection(t *testing.T) {
	for _, mode := range []string{"memory", "delete"} {
		t.Run(mode, func(t *testing.T) {
			path, dsn := "", ":memory:"
			if mode == "delete" {
				path = filepath.Join(t.TempDir(), "state.db")
				dsn = sqliteURI(path)
			}
			ctx := t.Context()
			s, err := openSQL(ctx, cachedSQLiteDriver, dsn, DialectSQLite, path, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			if err := s.openSQLiteReader(ctx, path); err != nil {
				t.Fatal(err)
			}
			if s.sqliteReader != nil || s.db.Stats().MaxOpenConnections != 1 {
				t.Fatalf("%s store does not use one pool with one connection", mode)
			}
			if _, err := s.ForTeam(ctx, DefaultTeam); err != nil {
				t.Fatal(err)
			}
		})
	}
}
