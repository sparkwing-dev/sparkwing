package store_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

func TestCloudQueueDeadlineUsesOneStatementAndIndexedCandidates(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			if dialect == "postgres" && os.Getenv(storetest.URLEnv) == "" {
				testenv.NoPostgres(t, storetest.URLEnv+" not set")
			}
			trace := &store.StatementTrace{}
			s := tracedPlanStore(t, dialect, trace)
			f := s.TestOnlyRankingFixture(t, true)
			f.At(time.Second)
			ctx := t.Context()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := s.DB().ExecContext(ctx, storetest.Rebind(s, query), args...); err != nil {
					t.Fatal(err)
				}
			}
			execution := []byte(`{"concurrency":[{"group":"stay","scope":"global","capacity":1,"cost":1,"on_limit":"queue","queue_timeout_ms":2000}]}`)
			exec(`UPDATE nodes SET execution_json=?,group_wait_started_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, execution, f.ReadyAt.UnixNano())
			demand := store.UnitDemand{CapabilityPrefix: f.Launcher, Kinds: []capability.UnitKind{capability.UnitNode}}
			want := f.ReadyAt.Add(2 * time.Second)
			check := func(jobs int) (string, []any) {
				t.Helper()
				deadline, query, args := s.ReadClaimQueueDeadlineForTest(t, demand, trace)
				if n := trace.Take().Statements; n != 1 || !deadline.Equal(want) {
					t.Fatalf("%d waiting jobs: %d statements, deadline %s, want %s", jobs, n, deadline, want)
				}
				return query, args
			}
			check(1)
			for i := 1; i < 200; i++ {
				exec(`INSERT INTO nodes(team,run_id,node_id,status,ready_at,group_wait_started_at,spec_json,execution_json,seq) VALUES ('a','run',?,'pending',?,?,?,?,?)`,
					fmt.Sprintf("wait-%d", i), f.ReadyAt.UnixNano(), f.ReadyAt.UnixNano(), []byte(`{}`), execution, i)
			}
			query, args := check(200)
			exec(`UPDATE nodes SET group_wait_started_at=? WHERE team='a' AND run_id='run' AND node_id='wait-100'`, f.ReadyAt.Add(time.Second).UnixNano())
			demand.Target = &store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "wait-100"}
			deadline, _, _ := s.ReadClaimQueueDeadlineForTest(t, demand, trace)
			if n := trace.Take().Statements; n != 1 || !deadline.Equal(want.Add(time.Second)) {
				t.Fatalf("bound deadline %s with %d statements, want %s with one", deadline, n, want.Add(time.Second))
			}
			if dialect != "postgres" {
				return
			}
			exec(`INSERT INTO nodes(team,run_id,node_id,status,outcome,finished_at,spec_json,execution_json,seq)
 SELECT 'a','run','done-'||g,'done','success',1,?,?,200+g FROM generate_series(1,8000) g`, []byte(`{}`), []byte(`{}`))
			exec(`ANALYZE nodes`)
			rows, err := s.DB().QueryContext(ctx, "EXPLAIN "+query, args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, line)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			for _, line := range plan {
				if strings.Contains(line, "idx_nodes_claim") || strings.Contains(line, "idx_nodes_outstanding") {
					t.Log(strings.TrimSpace(line))
					return
				}
			}
			t.Fatalf("queue deadline must use a queue index:\n%s", strings.Join(plan, "\n"))
		})
	}
}
