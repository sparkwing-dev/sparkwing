package store_test

import (
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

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
	for b.Loop() {
		p99, count, err := tenant.RecentLocalAttemptHistory(b.Context(), "history-pipeline-3999", "job")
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
	teststore.SeedLocalAttemptHistory(t, db, store.DefaultTeam, "pipeline", "job", 21)
	teststore.SeedLocalAttemptHistory(t, db, store.DefaultTeam, "other", "job", 3)
	sql := teststore.SQL(t, db)
	for _, query := range []string{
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
	p99, count, err := tenant.RecentLocalAttemptHistory(t.Context(), "history-pipeline-20", "job")
	if err != nil || p99 != 8000 || count != 17 {
		t.Fatalf("history = %d ms, %d samples, %v", p99, count, err)
	}
}
