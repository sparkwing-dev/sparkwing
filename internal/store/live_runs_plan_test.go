package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// safety: a fresh store has no planner statistics, like a local store, so its plan is the one the controller gets.
func livePlanIndexes(t *testing.T, query string, args ...any) ([]string, string) {
	t.Helper()
	s := newTestStore(t)
	conn, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	plan := explainLines(t, conn, `EXPLAIN QUERY PLAN `+query, args...)
	var names []string
	for _, name := range planIndexNames(plan) {
		if name != "" {
			names = append(names, name)
		}
	}
	return names, plan
}

func TestControllerReconcilePageReadsOnlyLiveRuns(t *testing.T) {
	got, plan := livePlanIndexes(t, controllerRunsPageSQLite, "", 100)
	if want := []string{"idx_runs_live"}; !slices.Equal(got, want) {
		t.Fatalf("reconcile page must read idx_runs_live, not run history; indexes %q, plan:\n%s", got, plan)
	}
}

func TestReaperSeeksToDueLeases(t *testing.T) {
	_, plan := livePlanIndexes(t, reaperCandidateSQL(DialectSQLite, expiredUnitsQuery), time.Now().UnixNano(), 100)
	for _, name := range []string{"idx_nodes_due_lease", "idx_triggers_due_lease", "idx_eval_units_due_lease"} {
		if !strings.Contains(plan, "SEARCH ") || !strings.Contains(plan, name+" (lease_expires_at<?)") {
			t.Fatalf("reaper must seek by expiry through %s:\n%s", name, plan)
		}
	}
}

func TestExecutionActivityCountsOnlyLiveRuns(t *testing.T) {
	now := time.Now().UnixNano()
	team := "default"
	got, plan := livePlanIndexes(t, executionActivitySQL(DialectSQLite), team, team, team, now, team, now, team, now, team, now, team)
	var runIndexes []string
	for _, name := range got {
		if strings.HasPrefix(name, "idx_runs_") {
			runIndexes = append(runIndexes, name)
		}
	}
	if !slices.Contains(runIndexes, "idx_runs_live") || slices.ContainsFunc(runIndexes, func(name string) bool { return name != "idx_runs_live" }) {
		t.Fatalf("execution activity must find live runs through idx_runs_live alone, not walk the team's runs; indexes %q, plan:\n%s", got, plan)
	}
}
