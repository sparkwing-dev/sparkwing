package store

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRunListFindsRetriesThroughRetryIndex(t *testing.T) {
	s := newTestStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	query := `EXPLAIN QUERY PLAN SELECT ` + runListColumns + ` FROM runs WHERE team = ? ORDER BY COALESCE(started_at,0) DESC, id DESC LIMIT ?`
	plan := explainLines(t, conn, query, "default", 51)
	var retryLines []string
	for line := range strings.SplitSeq(plan, "\n") {
		if strings.Contains(line, " retry ") || strings.HasSuffix(line, " retry") {
			retryLines = append(retryLines, line)
		}
	}
	if len(retryLines) != 1 || !strings.Contains(retryLines[0], "idx_runs_retry_of") || strings.Contains(retryLines[0], "idx_runs_created") {
		t.Fatalf("RetriedAs subquery must search idx_runs_retry_of, not walk the team's runs; plan:\n%s", plan)
	}
}

func TestRunListUsesPageAndSparseJobIndexes(t *testing.T) {
	s := newTestStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, order := range []string{"DESC", "ASC"} {
		query := `EXPLAIN QUERY PLAN SELECT ` + runListColumns + ` FROM runs WHERE team=? ORDER BY COALESCE(started_at,0) ` + order + `, id ` + order + ` LIMIT ?`
		plan := explainLines(t, conn, query, "default", 20)
		for _, seek := range []string{
			"SEARCH runs USING INDEX idx_runs_list_started (team=?)",
			"SEARCH n USING INDEX idx_nodes_run_attention (team=? AND run_id=?)",
			"SEARCH n USING INDEX idx_nodes_run_unfinished (team=? AND run_id=?)",
		} {
			if !strings.Contains(plan, seek) {
				t.Errorf("%s page does not seek %s:\n%s", order, seek, plan)
			}
		}
		if strings.Contains(plan, "SCAN n") {
			t.Errorf("%s page counts jobs by scanning them:\n%s", order, plan)
		}
		assertRunListAvoidsSort(t, conn, query, "default", 20)
	}
	plan := explainLines(t, conn, "EXPLAIN QUERY PLAN "+acceptedExpansionsSQL, "default", "run")
	if !strings.Contains(plan, "SEARCH nodes USING INDEX idx_nodes_accepted_expansions (team=? AND run_id=?)") {
		t.Errorf("accepted expansion lookup reads unrelated jobs:\n%s", plan)
	}
}

func assertRunListAvoidsSort(t *testing.T, conn *sql.Conn, query string, args ...any) {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		// perf: the retry subquery can sort its own matches; the outer page must stream in index order.
		if parent == 0 && strings.Contains(detail, "USE TEMP B-TREE FOR ORDER BY") {
			t.Errorf("run list page sorts its rows: %s", detail)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestRunListSeeksOnSingleFiltersAndDeepCursors(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	_, err := s.db.ExecContext(ctx, `WITH RECURSIVE history(n) AS (
		VALUES(1) UNION ALL SELECT n+1 FROM history WHERE n<10000
	) INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,started_at,log_retention_class,log_retention_days)
	SELECT 'default','run-'||n,n,CASE WHEN n<=20 THEN 'rare' ELSE 'common' END,'running',X'7B7D','h',1,'',
		CASE WHEN n<=20 THEN 'rare' ELSE 'main' END,'host','execute','account',n,n,'r30',30 FROM history`)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan := explainLines(t, conn, "EXPLAIN QUERY PLAN "+runTrendsQuery(true), "default", 1, "rare")
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "SEARCH runs USING INDEX idx_runs_pipeline (team=? AND pipeline=? AND <expr>>?)") ||
		strings.Contains(plan, "USE TEMP B-TREE FOR ORDER BY") {
		t.Errorf("pipeline trends do not seek in time order:\n%s", plan)
	}
	tenant, err := s.ForTeam(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		filter RunFilter
		seek   string
		sort   string
		first  int
	}{
		{"pipeline", RunFilter{Pipelines: []string{"rare"}, Limit: 20}, "idx_runs_pipeline (team=? AND pipeline=?)", "DESC", 20},
		{"branch", RunFilter{GitBranches: []string{"rare"}, Limit: 20}, "idx_runs_branch_started (team=? AND git_branch=?)", "DESC", 20},
		{"pipeline since", RunFilter{Pipelines: []string{"rare"}, Since: time.Unix(0, 1), Limit: 20}, "idx_runs_pipeline (team=? AND pipeline=? AND <expr>>?)", "DESC", 20},
		{"branch since", RunFilter{GitBranches: []string{"rare"}, Since: time.Unix(0, 1), Limit: 20}, "idx_runs_branch_started (team=? AND git_branch=? AND <expr>>?)", "DESC", 20},
		{"after", RunFilter{AfterStartedAt: 100, AfterID: "run-100", Limit: 20}, "idx_runs_list_started (team=? AND <expr><?)", "DESC", 99},
		{"before", RunFilter{BeforeStartedAt: 100, BeforeID: "run-100", Limit: 20}, "idx_runs_list_started (team=? AND <expr>>?)", "ASC", 120},
	} {
		t.Run(test.name, func(t *testing.T) {
			where, args, err := runFilterWhere(DialectSQLite, test.filter)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := s.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			query := `EXPLAIN QUERY PLAN SELECT ` + runListColumns + ` FROM runs WHERE team=?` +
				strings.Replace(where, " WHERE ", " AND ", 1) + ` ORDER BY COALESCE(started_at,0) ` + test.sort + `, id ` + test.sort + ` LIMIT ?`
			plan := explainLines(t, conn, query, append(append([]any{"default"}, args...), test.filter.Limit)...) //nolint:contextcheck // explainLines reads the plan under the test's own context.
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan, "SEARCH runs USING INDEX "+test.seek) {
				t.Errorf("page does not seek %s:\n%s", test.seek, plan)
			}
			page, err := tenant.ListRuns(ctx, test.filter)
			if err != nil || len(page) != 20 || page[0].ID != fmt.Sprintf("run-%d", test.first) {
				t.Fatalf("expected a 20-run page starting at run-%d, got %v, %v", test.first, page, err)
			}
		})
	}
}
