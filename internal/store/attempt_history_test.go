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

func BenchmarkRecentLocalJobHistory(b *testing.B) {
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
		history, err := tenant.RecentLocalJobHistory(b.Context(), "in-flight-0")
		if want := (runstate.JobHistory{MeanMS: 5000, P99MS: 5000, Samples: 20}); err != nil || history["job"] != want {
			b.Fatalf("history = %+v, %v; want %+v", history, err, want)
		}
	}
}

func TestRecentLocalJobHistoryFiltersTheLatestRuns(t *testing.T) {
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
			history, err := tenant.RecentLocalJobHistory(t.Context(), "in-flight-0")
			if job := history["job"]; err != nil || job.P99MS != tc.want || job.Samples != 15 {
				t.Fatalf("history = %+v, %v; want a p99 of %d ms from 15 samples", history, err, tc.want)
			}
		})
	}
}

func TestRecentLocalJobHistoryMeasuresEachJobsLocalAttempts(t *testing.T) {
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
		"UPDATE node_attempts SET outcome='skipped',failure_reason='skip_if',finished_at=started_at+1000000 WHERE run_id='history-pipeline-2'",
		"UPDATE nodes SET outcome='skipped' WHERE run_id='history-pipeline-2'",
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
	history, err := tenant.RecentLocalJobHistory(t.Context(), "in-flight-0")
	want := map[string]runstate.JobHistory{"job": {MeanMS: 3001, P99MS: 4001, Samples: 3}, "lint": {MeanMS: 7, P99MS: 7, Samples: 1}}
	if err != nil || !maps.Equal(history, want) {
		t.Fatalf("history = %+v, %v; want %+v: job's mean leaves out its skip, and lint leaves out its retried run", history, err, want)
	}
	if _, err := sql.ExecContext(t.Context(), "UPDATE runs SET repo_key='elsewhere' WHERE id LIKE 'history-pipeline-%'"); err != nil {
		t.Fatal(err)
	}
	if history, err := tenant.RecentLocalJobHistory(t.Context(), "in-flight-0"); err != nil || len(history) != 0 {
		t.Fatalf("history from another repository's runs = %v, %v", history, err)
	}
	if history, err := tenant.RecentLocalJobHistory(t.Context(), "no-such-run"); err != nil || len(history) != 0 {
		t.Fatalf("history for an unknown run = %v, %v", history, err)
	}
}
