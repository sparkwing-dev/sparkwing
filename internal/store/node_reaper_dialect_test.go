package store_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	clockfixture "github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestUnitReaperContinuesAfterTargetFailure(t *testing.T) {
	st := storetest.NewSQLite(t).Open(t)
	tenant := tenantFor(t, st, "acme")
	seedExpiredUnitNode(t, st, "acme", "bad", 1, 0)
	seedExpiredUnitNode(t, st, "acme", "good", 2, 0)
	if _, err := st.DB().Exec(`CREATE TRIGGER refuse_reap BEFORE UPDATE ON nodes WHEN OLD.run_id='bad' BEGIN SELECT RAISE(ABORT,'target refused'); END`); err != nil {
		t.Fatal(err)
	}
	page, err := st.AsOperator().ReapUnits(t.Context(), 10)
	if err == nil || !strings.Contains(err.Error(), "target refused") || len(page) != 1 || page[0].RunID != "good" {
		t.Fatalf("reap results=%+v, error=%v", page, err)
	}
	bad, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "bad", NodeID: "job"})
	if err != nil || bad.Status != runstate.StatusRunning || bad.Disruptions != 0 {
		t.Fatalf("failed target changed: %+v, %v", bad, err)
	}
}

func seedExpiredUnitNode(t *testing.T, st *store.Store, team store.Team, runID string, number, disruptions int) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, query), args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
VALUES (?,?,?,'ci','running',?,'request',1,'gh:1','host','execute','account',?,'r30',30)`, team, runID, number, []byte(`{}`), now.Add(-time.Hour).UnixNano())
	exec(`INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,claimed_by,capability_prefix,generation,attempt,disruptions,lease_expires_at,started_at)
VALUES (?,?,'job','running',?,?,'runner','claim',4,1,?,?,?)`, team, runID, []byte(`{"id":"job"}`), []byte(`{}`), disruptions, now.Add(-time.Minute).UnixNano(), now.Add(-time.Hour).UnixNano())
	exec(`INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at)
VALUES (?,?,'job',1,4,'runner','claim','runner','runner','remote',?)`, team, runID, now.Add(-time.Hour).UnixNano())
}

func TestUnitReaperBoundsNodeRecovery(t *testing.T) {
	st := storetest.Open(t)
	tenant := tenantFor(t, st, "acme")
	for i := range 3 {
		seedExpiredUnitNode(t, st, "acme", fmt.Sprintf("run-%d", i), i+1, 0)
	}
	seen := map[string]bool{}
	for _, size := range []int{2, 1, 0} {
		page, err := st.AsOperator().ReapUnits(t.Context(), 2)
		if err != nil || len(page) != size {
			t.Fatalf("page: %+v, %v, expected %d units", page, err, size)
		}
		for _, unit := range page {
			if seen[unit.RunID] || unit.Team != "acme" || !unit.Requeued || unit.Disruptions != 1 {
				t.Fatalf("recovered unit: %+v", unit)
			}
			seen[unit.RunID] = true
			row, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: runspec.RunID(unit.RunID), NodeID: runspec.NodeID(unit.NodeID)})
			if err != nil || row.Status != runstate.StatusPending || row.Generation != 4 || row.Attempt != 1 || row.ClaimedBy != "" || row.LeaseExpiresAt != nil || row.ApplicationRetries != 0 {
				t.Fatalf("requeued node: %+v, %v", row, err)
			}
		}
	}
}

func TestUnitReaperPreservesAgentLostAttempt(t *testing.T) {
	for _, disruptions := range []int{0, 2} {
		t.Run(fmt.Sprint(disruptions), func(t *testing.T) {
			st := storetest.Open(t)
			tenant := tenantFor(t, st, "acme")
			seedExpiredUnitNode(t, st, "acme", "run", 1, disruptions)
			page, err := st.AsOperator().ReapUnits(t.Context(), 1)
			if err != nil || len(page) != 1 || page[0].Failed != (disruptions == 2) || page[0].Disruptions != disruptions+1 {
				t.Fatalf("loss policy: %+v, %v", page, err)
			}
			row, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "job"})
			if err != nil || row.ClaimedBy != "" || row.LeaseExpiresAt != nil || row.Generation != 4 || row.ApplicationRetries != 0 {
				t.Fatalf("claim survived loss: %+v, %v", row, err)
			}
			if disruptions == 2 && (row.Outcome != runstate.NodeFailed || row.FinishedAt == nil) {
				t.Fatalf("disruption limit: %+v", row)
			}
			var outcome, reason string
			var finished int64
			if err := st.DB().QueryRowContext(t.Context(), `SELECT outcome,failure_reason,finished_at FROM node_attempts WHERE team='acme' AND run_id='run' AND node_id='job' AND attempt=1`).Scan(&outcome, &reason, &finished); err != nil || outcome != "failed" || reason != "agent_lost" || finished <= 0 {
				t.Fatalf("attempt loss: %s %s at %d, %v", outcome, reason, finished, err)
			}
		})
	}
}

func TestUnitReaperUsesTheLeaseDeadlineAcrossABackwardClockStep(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		deadline := time.Unix(1_800_000_000, 0)
		now := deadline.Add(-time.Nanosecond)
		st := target.Open(t, clockfixture.WithClock(func() time.Time { return now }))
		tenantFor(t, st, "acme")
		seedExpiredUnitNode(t, st, "acme", "first", 1, 0)
		seedExpiredUnitNode(t, st, "acme", "second", 2, 0)
		for id, expiry := range map[string]time.Time{"first": deadline, "second": deadline.Add(time.Second)} {
			if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, `UPDATE nodes SET lease_expires_at=? WHERE team='acme' AND run_id=?`), expiry.UnixNano(), id); err != nil {
				t.Fatal(err)
			}
		}
		for _, step := range []struct {
			time time.Time
			run  string
		}{
			{now, ""}, {deadline, "first"}, {deadline.Add(-time.Second), ""}, {deadline.Add(time.Second), "second"},
		} {
			now = step.time
			reaped, err := st.AsOperator().ReapUnits(t.Context(), 10)
			if err != nil || step.run == "" && len(reaped) != 0 || step.run != "" && (len(reaped) != 1 || reaped[0].RunID != step.run || !reaped[0].Requeued) {
				t.Fatalf("at %s: got %+v, %v; want reaped %q", now, reaped, err, step.run)
			}
		}
	})
}
