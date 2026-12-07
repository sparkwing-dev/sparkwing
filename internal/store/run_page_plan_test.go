package store_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func pageQuery(q store.RunPageQuery) store.RunPageQuery {
	q.Through, q.Limit = math.MaxInt64, 20
	return q
}

func TestRunPageIDQueryWalksTheListIndexForTheFiltersItHolds(t *testing.T) {
	st := storetest.OpenSQLite(t)
	now := time.Now()
	hinted := map[string]store.RunPageQuery{
		"status":                pageQuery(store.RunPageQuery{Statuses: []string{"running"}}),
		"excluded status":       pageQuery(store.RunPageQuery{ExcludeStatuses: []string{"success"}}),
		"sha prefix":            pageQuery(store.RunPageQuery{SHAPrefixes: []string{"abc"}}),
		"root runs":             pageQuery(store.RunPageQuery{RootOnly: true}),
		"children of a run":     pageQuery(store.RunPageQuery{ParentRunID: "parent"}),
		"started since":         pageQuery(store.RunPageQuery{StartedAfter: now.Add(-24 * time.Hour)}),
		"finished in a window":  pageQuery(store.RunPageQuery{FinishedAfter: now.Add(-48 * time.Hour), FinishedBefore: now.Add(-24 * time.Hour)}),
		"status below a cursor": {Through: 1500, Limit: 20, Statuses: []string{"failed"}},
	}
	for name, plan := range store.RunPageIDPlansForTest(t, st, "acme", hinted) {
		// perf: a local store has no planner statistics, like this fresh one, and must walk idx_runs_list_filter in
		// number order rather than read each run row, whose filtered columns sit after about 22 KB of blobs.
		if !strings.HasPrefix(plan, "SEARCH runs USING INDEX idx_runs_list_filter (team=? AND number>? AND number<?)") {
			t.Errorf("%s does not walk idx_runs_list_filter:\n%s", name, plan)
		}
		if strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("%s sorts instead of walking in number order:\n%s", name, plan)
		}
	}
}

func TestRunPageIDQueryLeavesUnheldFiltersToThePlanner(t *testing.T) {
	st := storetest.OpenSQLite(t)
	if _, err := teststore.Exec(t.Context(), st, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<10000)
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,started_at,finished_at,log_retention_class,log_retention_days)
SELECT 'default','run-'||i,i,'pipeline-'||i,'success',X'7B7D','h',1,'gh:1','host','execute','account',1,i,i+1,'r30',30 FROM seq`); err != nil {
		t.Fatal(err)
	}
	store.AnalyzeForTest(t, st)
	unhinted := map[string]store.RunPageQuery{
		"unfiltered":                  pageQuery(store.RunPageQuery{}),
		"pipeline":                    pageQuery(store.RunPageQuery{Pipelines: []string{"pipeline-5000"}}),
		"status and pipeline":         pageQuery(store.RunPageQuery{Statuses: []string{"success"}, Pipelines: []string{"pipeline-5000"}}),
		"branch":                      pageQuery(store.RunPageQuery{Branches: []string{"main"}}),
		"repository":                  pageQuery(store.RunPageQuery{Repos: []string{"acme/other"}}),
		"status, excluded pipeline":   pageQuery(store.RunPageQuery{Statuses: []string{"success"}, ExcludePipelines: []string{"pipeline-5000"}}),
		"status, excluded branch":     pageQuery(store.RunPageQuery{Statuses: []string{"success"}, ExcludeBranches: []string{"main"}}),
		"status, excluded repository": pageQuery(store.RunPageQuery{Statuses: []string{"success"}, ExcludeRepos: []string{"acme/other"}}),
	}
	plans := store.RunPageIDPlansForTest(t, st, "default", unhinted)
	for name, q := range unhinted {
		if query := store.RunPageIDQueryForTest(st, q); strings.Contains(query, "INDEXED BY") {
			t.Errorf("%s forces idx_runs_list_filter although its pipeline, branch or repository filter has another index:\n%s", name, query)
		}
	}
	// perf: with statistics, one pipeline among 10,000 is a seek in idx_runs_pipeline, not a walk of every run.
	for _, name := range []string{"pipeline", "status and pipeline"} {
		if !strings.Contains(plans[name], "(team=? AND pipeline=?") {
			t.Errorf("%s does not seek its pipeline:\n%s", name, plans[name])
		}
	}
}
