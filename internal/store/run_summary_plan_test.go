package store

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestSQLiteRunSummaryPlanReadsOnlyCoveringIndexes(t *testing.T) {
	st, err := Open(t.Context(), filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	conn, err := st.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, q := range []RunPageQuery{
		{},
		{Statuses: []string{"running"}, Pipelines: []string{"build"}},
		{Branches: []string{"missing"}},
		{Branches: []string{"main", "rare"}},
		{Pipelines: []string{"build"}, Branches: []string{"main", "rare"}},
		{Repos: []string{"org/repo"}, RootOnly: true},
	} {
		q.Through, q.Limit = 1000, 20
		where, values := runPageWhere(DialectSQLite, q)
		query, args := runSummaryPageStatement(DialectSQLite, "acme", q, where, values)
		plan := explainLines(t, conn, "EXPLAIN QUERY PLAN "+query, args...)
		for _, index := range []string{"idx_runs_list_inputs", "idx_runs_list_filter", "idx_runs_owner_snapshot_version"} {
			if !strings.Contains(plan, "USING COVERING INDEX "+index+" ") {
				t.Fatalf("run list needs a table row for %s:\n%s", index, plan)
			}
		}
		if len(q.Pipelines) == 1 && len(q.Branches) == 0 && !strings.Contains(plan, "idx_runs_list_pipeline_number (team=? AND pipeline=? AND number>? AND number<?)") {
			t.Fatalf("pipeline listing scans unrelated runs:\n%s", plan)
		}
		if len(q.Pipelines) == 0 && len(q.Branches) > 0 && !strings.Contains(plan, "idx_runs_list_branch_number (team=? AND git_branch=? AND number>? AND number<?)") {
			t.Fatalf("branch listing scans unrelated runs:\n%s", plan)
		}
		if len(q.Pipelines) > 0 && len(q.Branches) > 0 && !strings.Contains(plan, "idx_runs_list_pipeline_branch_number (team=? AND pipeline=? AND git_branch=? AND number>? AND number<?)") {
			t.Fatalf("combined listing scans unrelated branches or pipelines:\n%s", plan)
		}
		if len(q.Branches) > 1 && !strings.Contains(plan, "MERGE (UNION ALL)") {
			t.Fatalf("branch ranges are not merged in page order:\n%s", plan)
		}
		if strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("run list sorts the range before returning a page:\n%s", plan)
		}
	}
}

func TestSQLiteRunSummaryRespectsStatementLimits(t *testing.T) {
	for _, tc := range []struct {
		branches, statuses int
		compound           bool
	}{
		{16, 0, true},
		{17, 0, false},
		{8, 122, true},
		{8, 123, false},
		{500, 0, false},
		{252, 125, false},
		{100, 400, false},
	} {
		q := RunPageQuery{Limit: 20, Through: 1000}
		for i := range tc.branches {
			q.Branches = append(q.Branches, strconv.Itoa(i))
		}
		for i := range tc.statuses {
			q.Statuses = append(q.Statuses, strconv.Itoa(i))
		}
		where, values := runPageWhere(DialectSQLite, q)
		query, args := runSummaryPageStatement(DialectSQLite, "acme", q, where, values)
		if strings.Contains(query, "UNION ALL") != tc.compound || len(args) > 32766 {
			t.Fatalf("%d branches and %d statuses produced %d compound terms and %d parameters", tc.branches, tc.statuses, strings.Count(query, "UNION ALL")+1, len(args))
		}
	}
}

func TestRunAdmissionsWriteListingInputsWithTheirSource(t *testing.T) {
	insert := regexp.MustCompile(`(?i)\binsert\s+into\s+runs\s*\(([^)]+)\)`)
	update := regexp.MustCompile(`(?is)\bupdate\s+runs\s+set\b.*?\b(?:request_json|lineage_json)\s*=`)
	updateProjection := regexp.MustCompile(`(?is)\bupdate\s+runs\s+set\b.*?\blist_inputs_json\s*=`)
	var admissions int
	for _, stmt := range tenantSQLStatements(t) {
		if cols := insert.FindStringSubmatch(stmt.text); cols != nil {
			admissions++
			if !slices.Contains(scopeTokens(cols[1]), "list_inputs_json") {
				t.Errorf("%s: run admission omits list_inputs_json", stmt.pos)
			}
		}
		if update.MatchString(stmt.text) || (stmt.key != "backfillRunListInputs" && updateProjection.MatchString(stmt.text)) {
			t.Errorf("%s: sealed run inputs change after admission", stmt.pos)
		}
	}
	if admissions == 0 {
		t.Fatal("no run admissions checked")
	}
}
