package teststore

import (
	"fmt"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

// SeedLocalAttemptHistory writes finished five-second local attempts.
func SeedLocalAttemptHistory(t T, db *store.Store, team store.Team, pipeline, job string, count int) {
	t.Helper()
	ctx := t.Context()
	sql, err := registeredDB(db)
	if err != nil {
		t.Fatal(err)
	}
	for i := range count {
		id := fmt.Sprintf("history-%s-%d", pipeline, i)
		if err := SeedRun(db, ctx, team, store.Run{RunSummary: runstate.RunSummary{ID: id, Pipeline: pipeline, Status: "success"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := sql.ExecContext(ctx, rebind(db, `INSERT INTO nodes(team,run_id,node_id,status,outcome,attempt,started_at,finished_at,spec_json,execution_json)
VALUES (?,?,?,'done','success',1,1,5000000001,?,?)`), team, id, job, []byte("{}"), []byte("{}")); err != nil {
			t.Fatal(err)
		}
		if _, err := sql.ExecContext(ctx, rebind(db, `INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at,finished_at,outcome)
VALUES (?,?,?,1,1,'fixture','fixture','local','fixture','local',1,5000000001,'success')`), team, id, job); err != nil {
			t.Fatal(err)
		}
	}
}
