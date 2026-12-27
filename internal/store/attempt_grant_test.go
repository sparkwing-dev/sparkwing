package store

import (
	"database/sql"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

func TestAttemptStartsNoEarlierThanItsMachineGrant(t *testing.T) {
	const minute = int64(time.Minute)
	for _, tc := range []struct {
		name     string
		finished sql.NullInt64
		pending  bool
		retried  bool
		grant    int64
		want     sql.NullInt64
	}{
		{name: "grant ends a wait inside the attempt", grant: 5 * minute, want: sql.NullInt64{Int64: 5 * minute, Valid: true}},
		{name: "attempt started after its grant", grant: minute / 2, want: sql.NullInt64{Int64: minute, Valid: true}},
		{name: "grant recorded after the job finished", finished: sql.NullInt64{Int64: 6 * minute, Valid: true}, grant: 5 * minute, want: sql.NullInt64{Int64: 5 * minute, Valid: true}},
		{name: "job settled before the grant", finished: sql.NullInt64{Int64: 5 * minute, Valid: true}, grant: 5 * minute, want: sql.NullInt64{Int64: minute, Valid: true}},
		{name: "grant for a retried job", retried: true, grant: 5 * minute, want: sql.NullInt64{Int64: 5 * minute, Valid: true}},
		{name: "job has not started", pending: true, grant: 5 * minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tenant, _, _ := stateFixture(t)
			rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET started_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, minute)
			rewriteSchemaExec(t, tenant.s.db, `UPDATE node_attempts SET started_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, minute)
			if tc.finished.Valid {
				rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET status='done',outcome='success',claimed_by=NULL,capability_prefix='',lease_expires_at=NULL,finished_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, tc.finished)
				rewriteSchemaExec(t, tenant.s.db, `UPDATE node_attempts SET outcome='success',finished_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, tc.finished)
			}
			if tc.pending {
				rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET status='pending',started_at=NULL WHERE team='a' AND run_id='run' AND node_id='job'`)
			}
			if tc.retried {
				rewriteSchemaExec(t, tenant.s.db, `INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at,finished_at,outcome) VALUES ('a','run','job',1,1,'runner','claim','runner','runner','remote',?,?,'failed')`, minute/4, minute/2)
			}
			ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
			for range 2 {
				if err := tenant.StartAttemptAtGrant(t.Context(), ref, time.Unix(0, tc.grant)); err != nil {
					t.Fatal(err)
				}
			}
			var node sql.NullInt64
			var attempt int64
			if err := tenant.s.db.QueryRowContext(t.Context(), `SELECT n.started_at,a.started_at FROM nodes n JOIN node_attempts a ON a.team=n.team AND a.run_id=n.run_id AND a.node_id=n.node_id AND a.attempt=n.attempt WHERE n.team='a' AND n.run_id='run' AND n.node_id='job'`).Scan(&node, &attempt); err != nil {
				t.Fatal(err)
			}
			wantAttempt := tc.want.Int64
			if tc.pending {
				wantAttempt = minute
			}
			if node != tc.want || attempt != wantAttempt {
				t.Fatalf("job started at %v and its attempt at %d, want %v and %d", node, attempt, tc.want, wantAttempt)
			}
			if tc.retried {
				var first int64
				if err := tenant.s.db.QueryRowContext(t.Context(), `SELECT started_at FROM node_attempts WHERE team='a' AND run_id='run' AND node_id='job' AND attempt=1`).Scan(&first); err != nil {
					t.Fatal(err)
				}
				if first != minute/4 {
					t.Fatalf("attempt 1 started at %d after the grant for a later attempt, want %d", first, minute/4)
				}
			}
		})
	}
}
