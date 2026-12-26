package store_test

import (
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func seedInFlightAttemptRuns(t teststore.T, db *store.Store, pipeline string) {
	t.Helper()
	for i := range 8 {
		run := store.Run{RunSummary: runstate.RunSummary{ID: "in-flight-" + strconv.Itoa(i), Pipeline: pipeline, Status: "running"}}
		if err := teststore.SeedRun(db, t.Context(), store.DefaultTeam, run); err != nil {
			t.Fatal(err)
		}
	}
}

func BenchmarkRecentLocalAttemptHistory(b *testing.B) {
	db, err := teststore.Open(b, filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	tenant, err := db.ForTeam(b.Context(), store.DefaultTeam)
	if err != nil {
		b.Fatal(err)
	}
	teststore.SeedLocalAttemptHistory(b, db, store.DefaultTeam, "pipeline", "job", 4000)
	seedInFlightAttemptRuns(b, db, "pipeline")
	for b.Loop() {
		p99, count, err := tenant.RecentLocalAttemptHistory(b.Context(), "in-flight-0", "job")
		if err != nil || p99 != 5000 || count != 20 {
			b.Fatalf("history = %d ms, %d samples, %v", p99, count, err)
		}
	}
}

func TestRecentLocalAttemptHistoryFiltersTheLatestRuns(t *testing.T) {
	db, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tenant, err := db.ForTeam(t.Context(), store.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	teststore.SeedLocalAttemptHistory(t, db, store.DefaultTeam, "pipeline", "job", 23)
	teststore.SeedLocalAttemptHistory(t, db, store.DefaultTeam, "other", "job", 3)
	teststore.SeedTeam(t, db, "another")
	teststore.SeedLocalAttemptHistory(t, db, "another", "foreign", "job", 1)
	seedInFlightAttemptRuns(t, db, "pipeline")
	sql := teststore.SQL(t, db)
	for _, query := range []string{
		"UPDATE runs SET pipeline='pipeline' WHERE id='history-foreign-0'",
		"UPDATE runs SET repo_key='gh:2' WHERE id='history-pipeline-5'",
		"UPDATE runs SET intake_mode='publish' WHERE id='history-pipeline-6'",
		"UPDATE nodes SET outcome='memoized' WHERE run_id='history-pipeline-7'",
		"UPDATE node_attempts SET outcome='failed' WHERE run_id='history-pipeline-8'",
		"UPDATE node_attempts SET finished_at=90000000001 WHERE run_id IN ('history-foreign-0','history-pipeline-5','history-pipeline-6','history-pipeline-7','history-pipeline-8')",
		"UPDATE node_attempts SET finished_at=90000000001 WHERE run_id IN ('history-pipeline-0','history-other-0')",
		"UPDATE node_attempts SET executor_location='cloud',finished_at=90000000001 WHERE run_id='history-pipeline-1'",
		"UPDATE nodes SET attempt=2 WHERE run_id='history-pipeline-2'",
		"UPDATE node_attempts SET finished_at=started_at WHERE run_id='history-pipeline-3'",
		"UPDATE node_attempts SET finished_at=8000000001 WHERE run_id='history-pipeline-4'",
	} {
		if _, err := sql.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		nanos int64
		want  int64
	}{
		{8000000000, 8000},
		{30000900000, 30001},
		{900000, 1},
	} {
		t.Run(fmt.Sprint(tc.nanos), func(t *testing.T) {
			query := "UPDATE node_attempts SET finished_at=started_at+? WHERE run_id='history-pipeline-4'"
			if tc.want == 1 {
				query = "UPDATE node_attempts SET finished_at=started_at+? WHERE run_id LIKE 'history-pipeline-%' AND finished_at>started_at"
			}
			if _, err := sql.ExecContext(t.Context(), query, tc.nanos); err != nil {
				t.Fatal(err)
			}
			p99, count, err := tenant.RecentLocalAttemptHistory(t.Context(), "in-flight-0", "job")
			if err != nil || p99 != tc.want || count != 15 {
				t.Fatalf("history = %d ms, %d samples, %v; want %d ms and 15 samples", p99, count, err, tc.want)
			}
		})
	}
}

func TestRecentLocalJobDurationsAveragesEachJobsLocalSuccesses(t *testing.T) {
	db, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tenant, err := db.ForTeam(t.Context(), store.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	teststore.SeedLocalAttemptHistory(t, db, store.DefaultTeam, "pipeline", "job", 4)
	teststore.SeedLocalAttemptHistory(t, db, store.DefaultTeam, "other", "job", 2)
	seedInFlightAttemptRuns(t, db, "pipeline")
	sql := teststore.SQL(t, db)
	for _, query := range []string{
		"UPDATE node_attempts SET finished_at=started_at+2000000000 WHERE run_id='history-pipeline-0'",
		"UPDATE node_attempts SET finished_at=started_at+4000000002 WHERE run_id='history-pipeline-1'",
		"UPDATE node_attempts SET outcome='failed',finished_at=started_at+900000000000 WHERE run_id='history-pipeline-2'",
		"UPDATE node_attempts SET executor_location='cloud',finished_at=started_at+900000000000 WHERE run_id='history-pipeline-3'",
		"UPDATE node_attempts SET finished_at=started_at+900000000000 WHERE run_id LIKE 'history-other-%'",
		`INSERT INTO nodes(team,run_id,node_id,status,outcome,attempt,started_at,finished_at,spec_json,execution_json)
SELECT team,run_id,'lint',status,outcome,attempt,started_at,finished_at,spec_json,execution_json FROM nodes WHERE run_id LIKE 'history-pipeline-%'`,
		`INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at,finished_at,outcome)
SELECT team,run_id,'lint',attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at,started_at+7000000,outcome
FROM node_attempts WHERE run_id LIKE 'history-pipeline-%'`,
		"UPDATE nodes SET attempt=2 WHERE node_id='lint' AND run_id='history-pipeline-1'",
		"UPDATE node_attempts SET finished_at=started_at+900000000000 WHERE node_id='lint' AND run_id='history-pipeline-1'",
	} {
		if _, err := sql.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	if durations, err := tenant.RecentLocalJobDurations(t.Context(), "in-flight-0"); err != nil || len(durations) != 0 {
		t.Fatalf("history for empty plan = %v, %v", durations, err)
	}
	seedJobs := `INSERT INTO nodes(team,run_id,node_id,status,attempt,spec_json,execution_json)
 SELECT team,'in-flight-0',node_id,'pending',0,spec_json,execution_json FROM nodes WHERE run_id='history-pipeline-0'`
	if _, err := sql.ExecContext(t.Context(), seedJobs); err != nil {
		t.Fatal(err)
	}
	durations, err := tenant.RecentLocalJobDurations(t.Context(), "in-flight-0")
	want := map[string]int64{"job": 3001, "lint": 7}
	if err != nil || !maps.Equal(durations, want) {
		t.Fatalf("durations = %v, %v; want %v: job is the mean of its two local successes and lint omits its retried run", durations, err, want)
	}
	if _, err := sql.ExecContext(t.Context(), "DELETE FROM nodes WHERE run_id='in-flight-0' AND node_id='lint'"); err != nil {
		t.Fatal(err)
	}
	if durations, err := tenant.RecentLocalJobDurations(t.Context(), "in-flight-0"); err != nil || !maps.Equal(durations, map[string]int64{"job": 3001}) {
		t.Fatalf("history after removing lint = %v, %v", durations, err)
	}
	if _, err := sql.ExecContext(t.Context(), "UPDATE runs SET repo_key='elsewhere' WHERE id LIKE 'history-pipeline-%'"); err != nil {
		t.Fatal(err)
	}
	if durations, err := tenant.RecentLocalJobDurations(t.Context(), "in-flight-0"); err != nil || len(durations) != 0 {
		t.Fatalf("durations from another repository's runs = %v, %v", durations, err)
	}
	if durations, err := tenant.RecentLocalJobDurations(t.Context(), "no-such-run"); err != nil || len(durations) != 0 {
		t.Fatalf("durations for an unknown run = %v, %v", durations, err)
	}
}
