package store_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

func TestSetNodeAttentionWriteBudget(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			const nodes = 32
			trace := &store.StatementTrace{}
			s := tracedAttentionStore(t, dialect, trace)
			updates := seedAttentionUpdates(t, s, nodes)
			watches := make([]store.RunWatch, 0, nodes)
			for _, update := range updates {
				watch := s.WatchRun(update.Team, update.RunID)
				t.Cleanup(watch.Release)
				watches = append(watches, watch)
			}
			trace.Enabled.Store(true)
			err := s.AsOperator().SetNodeAttention(t.Context(), updates)
			trace.Enabled.Store(false)
			if err != nil {
				t.Fatal(err)
			}
			totals := trace.Take()
			if totals.Transactions != 1 || totals.Statements > 2 {
				t.Fatalf("%d nodes took %d transactions and %d statements, want one transaction and at most two statements", nodes, totals.Transactions, totals.Statements)
			}
			tenant := teststore.ForTeam(t, s, store.DefaultTeam)
			for i, update := range updates {
				select {
				case <-watches[i].Run:
					t.Fatalf("attention update notified the owner of %s", update.RunID)
				case <-watches[i].Team:
					t.Fatalf("attention update notified placement watchers for %s", update.Team)
				default:
				}
				run, err := tenant.GetRun(t.Context(), update.RunID)
				if err != nil || run.NeedsAttention != update.Reason {
					t.Fatalf("run %s = %+v, %v; want reason %q", update.RunID, run, err, update.Reason)
				}
			}
			clear := updates[0]
			clear.Reason = ""
			if err := s.AsOperator().SetNodeAttention(t.Context(), []store.NodeAttention{updates[0], clear}); err != nil {
				t.Fatal(err)
			}
			run, err := tenant.GetRun(t.Context(), clear.RunID)
			if err != nil || run.NeedsAttention != "" {
				t.Fatalf("run %s = %+v, %v; want its final reason cleared", clear.RunID, run, err)
			}
		})
	}
}

func tracedAttentionStore(t *testing.T, dialect string, trace *store.StatementTrace) *store.Store {
	t.Helper()
	if dialect == "postgres" {
		storetest.PostgresURL(t)
		dsn := freshPostgresDatabase(t)
		s := store.OpenTracedPostgresForTest(t, dsn, trace)
		teststore.RegisterPostgres(t, s, dsn)
		return s
	}
	path := filepath.Join(t.TempDir(), "state.db")
	s := store.OpenTracedSQLiteForTest(t, path, trace)
	teststore.RegisterSQLite(t, s, path)
	return s
}

func seedAttentionUpdates(t *testing.T, s *store.Store, count int) []store.NodeAttention {
	t.Helper()
	updates := make([]store.NodeAttention, 0, count)
	for i := range count {
		runID := fmt.Sprintf("attention-%04d", i)
		seedMatchNode(t, s, runID, "", 1, "tool:terraform")
		updates = append(updates, store.NodeAttention{
			Team: store.DefaultTeam, RunID: runID, NodeID: "work", Reason: "no claimant for " + runID,
		})
	}
	return updates
}

func TestSetNodeAttentionCommitsBeforeWaitingOnContendedNode(t *testing.T) {
	s := storetest.Open(t)
	if s.Dialect() != store.DialectPostgres {
		t.Skip("SQLite serializes every writer, so there is no row lock to order")
	}
	ctx := context.Background()
	seedMatchNode(t, s, "run-x", "", 1, "tool:terraform")
	seedMatchNode(t, s, "run-y", "", 1, "tool:terraform")
	holder, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, `SELECT 1 FROM nodes WHERE run_id = 'run-y' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.AsOperator().SetNodeAttention(ctx, []store.NodeAttention{
			{Team: store.DefaultTeam, RunID: "run-x", NodeID: "work", Reason: "x"},
			{Team: store.DefaultTeam, RunID: "run-y", NodeID: "work", Reason: "y"},
		})
	}()
	// safety: once the sweep waits on run-y's lock it has written run-x, so
	// run-x's reason must already be visible to another reader.
	blocked := 0
	for range 100000 {
		if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity
 WHERE wait_event_type = 'Lock' AND query LIKE '%UPDATE nodes SET attention_reason%'`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked > 0 {
			break
		}
	}
	if blocked == 0 {
		t.Fatal("the sweep never waited on run-y's lock")
	}
	if run, err := teststore.ForTeam(t, s, store.DefaultTeam).GetRun(ctx, "run-x"); err != nil || run.NeedsAttention != "x" {
		t.Fatalf("run-x = %+v, %v; its reason is not committed while run-y's lock is held, so the sweep holds both", run, err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if run, err := teststore.ForTeam(t, s, store.DefaultTeam).GetRun(ctx, "run-y"); err != nil || run.NeedsAttention != "y" {
		t.Fatalf("run-y = %+v, %v; want its reason once the lock is released", run, err)
	}
}

func seedMatchNode(t *testing.T, s *store.Store, runID, repoURL string, cores float64, needs ...string) {
	t.Helper()
	ctx := context.Background()
	seedRepoTrigger(t, s, runID, repoURL, time.Now())
	plan := `{"nodes":[{"id":"work","modifiers":{"res_cores":` + strconv.FormatFloat(cores, 'f', -1, 64) + `}}]}`
	if _, err := s.DB().ExecContext(ctx, storetest.Rebind(s, `UPDATE runs SET spec_json = ?, spec_hash = 'spec', plan_json = ?, plan_hash = 'plan', sealed_at = 1 WHERE id = ?`), []byte(`{}`), []byte(plan), runID); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedNode(s, ctx, store.Node{
		RunID: runID, NodeID: "work", Status: "pending", NeedsLabels: needs,
		RequestedCores: cores,
	}); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedNodeReady(s, ctx, runID, "work"); err != nil {
		t.Fatal(err)
	}
}
