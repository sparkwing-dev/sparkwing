package store_test

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	clockfixture "github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestOperatorQueueCountsPartitionPersistedStates(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		now := time.Unix(1_800_000_000, 0)
		st := target.Open(t, clockfixture.WithClock(func() time.Time { return now }))
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, query), args...); err != nil {
				t.Fatal(err)
			}
		}
		exec("INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1),('b',1,1)")
		teams := []string{"a", "b", "a", "a", "a"}
		for i, status := range []string{"pending", "running", "success", "failed", "cancelled"} {
			var finished any
			if i >= 2 {
				finished = now.UnixNano()
			}
			exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES (?,?,?,'pipeline',?,?,'request',1,'gh:1','host','execute','account',1,?,'r30',30)`, teams[i], fmt.Sprintf("run-%d", i), i+1, status, []byte(`{}`), finished)
		}
		want := make(map[string]int)
		for _, state := range store.QueueStates() {
			want[state] = 0
		}
		random := rand.New(rand.NewPCG(401, 807))
		states := []string{"waiting", "ready", "claimed", "running", "approval_pending", "success", "failed", "cancelled", "skipped", "memoized", "superseded"}
		for i := range 256 {
			run := i % len(teams)
			state := states[i%len(states)]
			status, outcome, prefix := "pending", "", ""
			var ready, holder, expiry, started, finished any
			var generation, attempt int
			if random.IntN(2) == 0 || state == "ready" {
				ready = now.UnixNano()
			}
			switch state {
			case "waiting":
				ready = nil
			case "ready":
			case "claimed", "running":
				holder, prefix, generation = fmt.Sprintf("holder-%d", i%3), "claim", 1
				expiry = now.Add(time.Duration(random.IntN(3)-1) * time.Minute).UnixNano()
				if state == "running" {
					status, attempt, started = "running", 1, now.UnixNano()
				}
			case "approval_pending":
				status = state
			default:
				status, outcome, finished = "done", state, now.UnixNano()
			}
			exec(`INSERT INTO nodes(team,run_id,node_id,status,outcome,ready_at,claimed_by,capability_prefix,generation,attempt,lease_expires_at,finished_at,started_at,spec_json,execution_json)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, teams[run], fmt.Sprintf("run-%d", run), fmt.Sprintf("job-%d", i), status, outcome, ready, holder, prefix, generation, attempt, expiry, finished, started, []byte(`{}`), []byte(`{}`))
			if run < 2 && status != "done" {
				want[state]++
			}
		}
		for range 2 {
			got, err := st.AsOperator().CountNodesByQueueState(t.Context())
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("queue partition: %v, %v; want %v", got, err, want)
			}
			now = now.Add(24 * time.Hour)
		}
	})
}

func TestMaintainedQueueCountsMatchARecountThroughStateChanges(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		target := storetest.NewSQLite(t)
		st := target.Open(t)
		ctx := t.Context()
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := st.DB().ExecContext(ctx, storetest.Rebind(st, query), args...); err != nil {
				t.Fatal(err)
			}
		}
		const runs = 5
		for i := range runs {
			exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
VALUES ('default',?,?,'ci','pending',?,'request',1,'gh:1','host','execute','account',1,'r30',30)`, fmt.Sprint(i), i+1, []byte(`{}`))
		}
		recount := func() map[string]int {
			t.Helper()
			want := map[string]int{"waiting": 0, "ready": 0, "claimed": 0, "running": 0, "approval_pending": 0}
			rows, err := st.DB().QueryContext(ctx, `SELECT n.status,n.ready_at,n.claimed_by FROM nodes n
JOIN runs r ON r.team=n.team AND r.id=n.run_id WHERE r.finished_at IS NULL AND n.status<>'done'`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var status string
				var ready sql.NullInt64
				var holder sql.NullString
				if err := rows.Scan(&status, &ready, &holder); err != nil {
					t.Fatal(err)
				}
				switch {
				case status != "pending":
					want[status]++
				case holder.String != "":
					want["claimed"]++
				case ready.Valid:
					want["ready"]++
				default:
					want["waiting"]++
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			return want
		}
		op := st.AsOperator()
		check := func() {
			t.Helper()
			want := recount()
			if got, err := op.CountNodesByQueueState(ctx); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("maintained counts %v (%v), recount %v", got, err, want)
			}
		}
		r := rand.New(rand.NewPCG(922, 113))
		for range 150 {
			node := fmt.Sprint(r.IntN(9))
			run := fmt.Sprint(r.IntN(runs))
			switch r.IntN(5) {
			case 0:
				exec(`DELETE FROM nodes WHERE team='default' AND run_id=? AND node_id=?`, run, node)
			case 1:
				if r.IntN(2) == 0 {
					exec(`UPDATE runs SET status='success',finished_at=2 WHERE team='default' AND id=?`, run)
				} else {
					exec(`UPDATE runs SET status='running',finished_at=NULL WHERE team='default' AND id=?`, run)
				}
			default:
				status, outcome, prefix := "pending", "", ""
				var ready, holder, expiry, started, finished any
				var attempt, generation int
				switch r.IntN(6) {
				case 1:
					ready = 2
				case 2, 3:
					ready, holder, prefix, expiry, generation = 2, "runner", "token", 9, 1
					if r.IntN(2) == 0 {
						status, started, attempt = "running", 3, 1
					}
				case 4:
					status = "approval_pending"
				case 5:
					status, outcome, finished = "done", "success", 5
				}
				exec(`INSERT INTO nodes(team,run_id,node_id,status,outcome,ready_at,claimed_by,capability_prefix,generation,lease_expires_at,started_at,attempt,finished_at,spec_json,execution_json)
VALUES ('default',?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(team,run_id,node_id) DO UPDATE SET status=excluded.status,outcome=excluded.outcome,ready_at=excluded.ready_at,claimed_by=excluded.claimed_by,
capability_prefix=excluded.capability_prefix,generation=excluded.generation,lease_expires_at=excluded.lease_expires_at,started_at=excluded.started_at,
attempt=excluded.attempt,finished_at=excluded.finished_at`, run, node, status, outcome, ready, holder, prefix, generation, expiry, started, attempt, finished, []byte(`{}`), []byte(`{}`))
			}
			check()
		}
		tx, err := st.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM nodes`); err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		check()
		exec(`DELETE FROM runs WHERE team='default' AND id IN ('0','1','2')`)
		check()
		exec(`UPDATE queue_state_counts SET ready=ready+40 WHERE singleton=1`)
		if delta, err := op.RepairQueueStateCounts(ctx); err != nil || delta["ready"] != -40 {
			t.Fatalf("repair delta %v, %v", delta, err)
		}
		check()
		if delta, err := op.RepairQueueStateCounts(ctx); err != nil || len(delta) != 0 {
			t.Fatalf("second recount delta %v, %v", delta, err)
		}
		exec(`DELETE FROM queue_state_counts WHERE singleton=1`)
		if delta, err := op.RepairQueueStateCounts(ctx); err != nil || !reflect.DeepEqual(delta, recount()) {
			t.Fatalf("missing counter repair %v, %v", delta, err)
		}
		check()
	})
}
