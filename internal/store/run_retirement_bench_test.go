package store_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

// safety: seedSmallRuns stores n finished runs shaped like a busy local controller's history: two jobs, three events
// and two log slots each, with a 25 KB stored request, all on one pipeline and branch and old enough to expire.
func seedSmallRuns(tb testing.TB, st *store.Store, n int) {
	tb.Helper()
	request := bytes.Repeat([]byte{'x'}, 25_000)
	old := time.Now().Add(-60 * 24 * time.Hour).UnixNano()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO teams(name,created_at,updated_at) VALUES ('small',1,1)`, nil},
		{`WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM r WHERE i < ?)
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
SELECT 'small','small-' || i,i,'nightly','success',?,'request',1,'gh:1','main','host','execute','account',1,CAST(? AS BIGINT) + i,'r30',30 FROM r`, []any{n, request, old}},
		{`INSERT INTO run_event_counters(team,run_id,event_count,event_bytes) SELECT team,id,3,900 FROM runs WHERE team = 'small'`, nil},
		{`INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json) SELECT team,id,'build','pending',?,? FROM runs WHERE team = 'small'`, []any{[]byte(`{}`), []byte(`{}`)}},
		{`INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json) SELECT team,id,'test','pending',?,? FROM runs WHERE team = 'small'`, []any{[]byte(`{}`), []byte(`{}`)}},
		{`INSERT INTO events(team,run_id,seq,kind,ts) SELECT team,id,1,'run_started',1 FROM runs WHERE team = 'small'
UNION ALL SELECT team,id,2,'job_finished',1 FROM runs WHERE team = 'small' UNION ALL SELECT team,id,3,'run_success',1 FROM runs WHERE team = 'small'`, nil},
		{`INSERT INTO log_streams(team,run_id,id,subject_kind,generation,unit_kind,prefix,retention_class,created_at,updated_at)
SELECT team,id,'stream','owner_unit',1,'plan','stream','r30',1,1 FROM runs WHERE team = 'small'`, nil},
		{`INSERT INTO log_slots(team,run_id,stream_id,generation,n,size,committed,object_key,created_at)
SELECT team,id,'stream',1,0,3000,1,'logs/r30/teams/small/runs/' || id || '/0',1 FROM runs WHERE team = 'small'
UNION ALL SELECT team,id,'stream',1,1,3000,1,'logs/r30/teams/small/runs/' || id || '/1',1 FROM runs WHERE team = 'small'`, nil},
	} {
		if _, err := st.DB().Exec(storetest.Rebind(st, statement.query), statement.args...); err != nil {
			tb.Fatalf("%s: %v", statement.query, err)
		}
	}
	if err := st.AsOperator().SetStorageSettings(tb.Context(), store.StorageSettings{RunRetentionDays: 30}); err != nil {
		tb.Fatal(err)
	}
}

// safety: benchmarkStore opens a file-backed SQLite store, or a PostgreSQL one when the suite selects it.
func benchmarkStore(b *testing.B) *store.Store {
	b.Helper()
	if os.Getenv("SPARKWING_TEST_STORE") == "postgres" {
		return storetest.OpenPostgresFor(b)
	}
	st, err := teststore.Open(b, filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = st.Close() })
	return st
}

// BenchmarkRetireSmallRuns reports the cost of retiring one small run, through the same mark and step calls the
// controller's worker makes, and the slowest single step.
func BenchmarkRetireSmallRuns(b *testing.B) {
	st := benchmarkStore(b)
	seedSmallRuns(b, st, b.N)
	op := st.AsOperator()
	logs := &keyRecorder{}
	var steps []time.Duration
	retired := 0
	b.ResetTimer()
	for retired < b.N-1 {
		marked, err := op.MarkExpiredRuns(b.Context(), 100)
		if err != nil {
			b.Fatal(err)
		}
		pending, err := op.PendingRetirements(b.Context(), 100)
		if err != nil {
			b.Fatal(err)
		}
		if len(marked) == 0 && len(pending) == 0 {
			break
		}
		for _, run := range pending {
			for {
				began := time.Now()
				progress, err := op.RetireRun(b.Context(), run, logs)
				steps = append(steps, time.Since(began))
				if err != nil {
					b.Fatal(err)
				}
				if progress.Done {
					retired++
				}
				if progress.Done || progress.Waiting || progress.Busy {
					break
				}
			}
		}
	}
	b.StopTimer()
	if want := b.N - 1; retired != want {
		b.Fatalf("retired %d of %d small runs, the newest being kept", retired, want)
	}
	if len(steps) == 0 {
		return
	}
	slices.Sort(steps)
	b.ReportMetric(float64(len(steps))/float64(max(retired, 1)), "steps/run")
	b.ReportMetric(float64(steps[len(steps)*95/100].Microseconds()), "p95-step-µs")
	b.ReportMetric(float64(steps[len(steps)-1].Microseconds()), "max-step-µs")
}

func TestManySmallRunsRetireInOneStepEach(t *testing.T) {
	st := storetest.Open(t)
	seedSmallRuns(t, st, 250)
	logs := &keyRecorder{}
	steps, retired, err := driveRetirement(t, st, logs, -1)
	if err != nil || len(retired) != 249 {
		t.Fatalf("retired %d of 249 small runs: %v", len(retired), err)
	}
	if steps != len(retired) || len(logs.deleted) != 2*249 {
		t.Fatalf("retiring %d small runs took %d steps and %d log deletes, want one step and two deletes each", len(retired), steps, len(logs.deleted))
	}
}
