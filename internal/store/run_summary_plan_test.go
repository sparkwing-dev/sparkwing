package store

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSQLiteRunSummaryPlanReadsOnlyCoveringIndexes(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	conn, err := st.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	for _, q := range []RunPageQuery{{}, {Statuses: []string{"running"}, Pipelines: []string{"build"}}, {Branches: []string{"missing"}}, {Repos: []string{"org/repo"}, RootOnly: true}} {
		where, values := runPageWhere(DialectSQLite, q)
		args := append([]any{"acme", "acme", 0, 1000}, append(values, 20)...)
		plan := explainLines(t, conn, "EXPLAIN QUERY PLAN "+runSummaryPageSQL(DialectSQLite, q, where), args...)
		for _, index := range []string{"idx_runs_list_inputs", "idx_runs_list_filter", "idx_runs_owner_snapshot_version"} {
			if !strings.Contains(plan, "USING COVERING INDEX "+index+" ") {
				t.Fatalf("run list needs a table row for %s:\n%s", index, plan)
			}
		}
		if len(q.Pipelines) == 1 && !strings.Contains(plan, "idx_runs_list_pipeline_number (team=? AND pipeline=? AND number>? AND number<?)") {
			t.Fatalf("pipeline listing scans unrelated runs:\n%s", plan)
		}
		if len(q.Branches) == 1 && !strings.Contains(plan, "idx_runs_list_branch_number (team=? AND git_branch=? AND number>? AND number<?)") {
			t.Fatalf("branch listing scans unrelated runs:\n%s", plan)
		}
		if strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("run list sorts the range before returning a page:\n%s", plan)
		}
	}
}

func TestRunAdmissionsWriteListingInputsWithTheirSource(t *testing.T) {
	insert := regexp.MustCompile(`(?i)\binsert\s+into\s+runs\s*\(([^)]+)\)`)
	update := regexp.MustCompile(`(?is)\bupdate\s+runs\s+set\b.*?\b(?:request_json|lineage_json)\s*=`)
	var admissions int
	for _, stmt := range tenantSQLStatements(t) {
		if cols := insert.FindStringSubmatch(stmt.text); cols != nil {
			admissions++
			if !slices.Contains(scopeTokens(cols[1]), "list_inputs_json") {
				t.Errorf("%s: run admission omits list_inputs_json", stmt.pos)
			}
		}
		if update.MatchString(stmt.text) {
			t.Errorf("%s: sealed run inputs change after admission", stmt.pos)
		}
	}
	if admissions == 0 {
		t.Fatal("no run admissions checked")
	}
}
