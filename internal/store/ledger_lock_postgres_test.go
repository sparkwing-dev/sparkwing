package store_test

import (
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestPostgresLedgerLockSurvivesReuseAndSavepointRollback(t *testing.T) {
	storetest.PostgresURL(t)
	trace := &store.StatementTrace{}
	st := tracedPlanStore(t, "postgres", trace)
	ctx := t.Context()
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1),('b',1,1)`); err != nil {
		t.Fatal(err)
	}
	check := func(team store.Team, held bool) {
		t.Helper()
		var free bool
		if err := st.DB().QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, "sparkwing/ledger/"+string(team)).Scan(&free); err != nil {
			t.Fatal(err)
		}
		if free == held {
			t.Fatalf("team %s advisory lock free=%t, want held=%t", team, free, held)
		}
	}
	trace.Enabled.Store(true)
	if err := st.ExerciseLedgerSavepointForTest(ctx, "a", "b", check); err != nil {
		t.Fatal(err)
	}
	trace.Enabled.Store(false)
	check("a", false)
	check("b", false)
	if got := trace.Take().LedgerLocks; got != 3 {
		t.Fatalf("ledger lock statements = %d, want one for team a and two for team b", got)
	}
}

func TestPostgresHeartbeatKeepsLedgerHeldThroughItsWrites(t *testing.T) {
	storetest.PostgresURL(t)
	trace := &store.StatementTrace{}
	checked := 0
	traceJobLifecycle(t, trace, 1, 1, func(step string, st *store.Store) {
		assertLedger := func(held bool) {
			t.Helper()
			trace.Enabled.Store(false)
			defer trace.Enabled.Store(true)
			var free bool
			if err := st.DB().QueryRowContext(t.Context(), `SELECT pg_try_advisory_xact_lock(hashtext($1))`, "sparkwing/ledger/clock-plan").Scan(&free); err != nil {
				t.Fatal(err)
			}
			if free == held {
				t.Fatalf("heartbeat ledger lock free=%t, want held=%t", free, held)
			}
		}
		switch step {
		case "start":
			acquired := false
			trace.BeforeStatement = func(sql string) {
				if acquired {
					assertLedger(true)
					checked++
				}
				if sql == `SELECT pg_advisory_xact_lock(hashtext($1))` {
					if acquired {
						t.Fatal("heartbeat acquired the ledger lock more than once")
					}
					assertLedger(false)
					acquired = true
				}
			}
		case "renewal":
			trace.BeforeStatement = nil
			assertLedger(false)
		}
	})
	if checked == 0 {
		t.Fatal("heartbeat test observed no statements under the ledger lock")
	}
}
