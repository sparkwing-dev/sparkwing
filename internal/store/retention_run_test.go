package store

import (
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

func TestRetentionUsesFinishTimeForLongRunningWork(t *testing.T) {
	s, tenant, now := maintenanceStore(t)
	maintenanceRun(t, s, "recent", 1, runstate.RunSuccess)
	rewriteSchemaExec(t, s.db, `UPDATE runs SET started_at=? WHERE id='recent'`, now.Add(-120*24*time.Hour).UnixNano())
	rewriteSchemaExec(t, s.db, `INSERT INTO settings(key,value) VALUES ('operator.run_retention_days',?)`, []byte(`90`))
	if runs, _, err := retireExpiredRuns(t, s, nil); err != nil || runs != 0 {
		t.Fatalf("recent finish pruned: %d err=%v", runs, err)
	}
	if run, err := tenant.ReadRun(t.Context(), "recent"); err != nil || run.FinishedAt == nil || !run.FinishedAt.Equal(*now) {
		t.Fatalf("recent run: %+v err=%v", run, err)
	}
}

func TestRetentionFailureKeepsOnlyThatRunMarked(t *testing.T) {
	s, tenant, now := maintenanceStore(t)
	for i, id := range []string{"first", "second"} {
		maintenanceRun(t, s, id, i+1, runstate.RunFailed)
		rewriteSchemaExec(t, s.db, `UPDATE runs SET finished_at=? WHERE id=?`, now.Add(-120*24*time.Hour).UnixNano(), id)
		rewriteSchemaExec(t, s.db, "INSERT INTO run_event_counters(team,run_id,event_count,event_bytes) SELECT team,id,0,17 FROM runs WHERE id=?", id)
	}
	addNewerRunOnBranch(t, s, "a", "second")
	rewriteSchemaExec(t, s.db, `INSERT INTO settings(key,value) VALUES ('operator.run_retention_days',?)`, []byte(`90`))
	rewriteSchemaExec(t, s.db, `CREATE TRIGGER deny_second_delete BEFORE DELETE ON runs WHEN OLD.id='second' BEGIN SELECT RAISE(ABORT,'retained'); END`)
	runs, released, err := retireExpiredRuns(t, s, nil)
	if err == nil || runs != 1 || released != 17 {
		t.Fatalf("failed pass retired %d runs releasing %d: %v", runs, released, err)
	}
	if _, err := tenant.ReadRun(t.Context(), "second"); err != nil {
		t.Fatalf("failed pass lost second: %v", err)
	}
	rewriteSchemaCount(t, s.db, "run_retirements", 1)
	rewriteSchemaExec(t, s.db, `DROP TRIGGER deny_second_delete`)
	// safety: the failed run waits out a backoff; this stands for the backoff having passed.
	rewriteSchemaExec(t, s.db, `UPDATE run_retirements SET next_at=0`)
	runs, released, err = retireExpiredRuns(t, s, nil)
	if err != nil || runs != 1 || released != 17 {
		t.Fatalf("resumed pass retired %d runs releasing %d: %v", runs, released, err)
	}
	rewriteSchemaCount(t, s.db, "runs", 1)
	rewriteSchemaCount(t, s.db, "run_retirements", 0)
}
