package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
)

const retainedRunsPerTeam = 3000

// safety: finished runs and their done triggers outnumber the live rows a hundredfold, so a read that walks history
// rather than idx_runs_live shows in its PostgreSQL plan.
func seedLiveRunHistory(t *testing.T, st *store.Store, now time.Time) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.DB().ExecContext(t.Context(), storetest.Rebind(st, query), args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, team := range []store.Team{"acme", "beta"} {
		tenantFor(t, st, team)
	}
	body := []byte(`{}`)
	exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days,spec_json,spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,parent_run_id,parent_node_id)
SELECT t.name,t.name||'-old-'||i,i,'ci','success',?,'h',1,'gh:1','controller','execute','account',1,2,'r30',30,?,'h',1,?,'h',1,
 CASE WHEN i%3=0 THEN t.name||'-old-'||(i-1) ELSE '' END,CASE WHEN i%3=0 THEN 'job' ELSE '' END
FROM seq, teams t WHERE t.name IN ('acme','beta')`, retainedRunsPerTeam, body, body, body)
	exec(`INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,expires_at,finished_at,needs_labels,prefers_labels)
SELECT team,id,'done','trigger',1,1,2,2,?,? FROM runs`, []byte(`[]`), []byte(`[]`))

	type run struct {
		team, id, status, dispatch, intake string
		sealed                             bool
		accepted                           int
		parent, retryOf                    string
		detached, cancelled                bool
	}
	number := map[string]int{"acme": retainedRunsPerTeam, "beta": retainedRunsPerTeam}
	for _, r := range []run{
		{team: "acme", id: "live-1", status: "running", dispatch: "controller", intake: "execute", sealed: true, accepted: 1},
		{team: "beta", id: "live-2", status: "running", dispatch: "controller", intake: "execute", sealed: true, accepted: 1},
		{team: "acme", id: "live-3", status: "pending", dispatch: "controller", intake: "execute", sealed: true, accepted: 2},
		{team: "beta", id: "live-4", status: "pending", dispatch: "controller", intake: "execute", sealed: true, accepted: 1},
		{team: "acme", id: "live-5", status: "running", dispatch: "controller", intake: "execute", sealed: true, accepted: 1},
		{team: "acme", id: "live-1a-host", status: "running", dispatch: "host", intake: "execute", sealed: true},
		{team: "acme", id: "live-1b-unsealed", status: "pending", dispatch: "controller", intake: "execute", accepted: 1},
		{team: "acme", id: "live-1c-unaccepted", status: "running", dispatch: "controller", intake: "execute", sealed: true},
		{team: "acme", id: "live-1d-publish", status: "running", dispatch: "controller", intake: "publish", sealed: true, accepted: 1},
		{team: "acme", id: "live-1e-done", status: "success", dispatch: "controller", intake: "execute", sealed: true, accepted: 1},
		{team: "acme", id: "child-1", status: "running", dispatch: "host", intake: "execute", sealed: true, parent: "acme-old-10"},
		{team: "beta", id: "child-2", status: "pending", dispatch: "host", intake: "execute", parent: "beta-old-20"},
		{team: "acme", id: "child-3-awaited", status: "running", dispatch: "host", intake: "execute", sealed: true, parent: "live-1a-host"},
		{team: "acme", id: "child-4-retry", status: "running", dispatch: "host", intake: "execute", sealed: true, parent: "acme-old-10", retryOf: "acme-old-11"},
		{team: "acme", id: "child-5-detached", status: "running", dispatch: "host", intake: "execute", sealed: true, parent: "acme-old-10", detached: true},
		{team: "acme", id: "child-6-cancelling", status: "running", dispatch: "host", intake: "execute", sealed: true, parent: "acme-old-10", cancelled: true},
		{team: "acme", id: "child-7-parent-cancelling", status: "running", dispatch: "host", intake: "execute", sealed: true, parent: "live-1c-unaccepted"},
	} {
		number[r.team]++
		var finished, sealedAt, spec, cancel any
		specHash, lineage := "", []byte(`{}`)
		if r.status == "success" {
			finished = now.UnixNano()
		}
		if r.sealed {
			sealedAt, spec, specHash = int64(1), body, "h"
		}
		if r.detached {
			lineage = []byte(`{"detached":true}`)
		}
		if r.cancelled {
			cancel = now.UnixNano()
		}
		exec(`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days,spec_json,spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,parent_run_id,parent_node_id,retry_of,lineage_json,cancel_requested_at)
VALUES (?,?,?,'ci',?,?,'h',1,'gh:1',?,?,'account',?,?,'r30',30,?,?,?,?,?,?,?,'job',?,?,?)`,
			r.team, r.id, number[r.team], r.status, body, r.dispatch, r.intake, now.Add(-time.Hour).UnixNano(), finished,
			spec, specHash, sealedAt, spec, specHash, r.accepted, r.parent, r.retryOf, lineage, cancel)
	}
	exec(`UPDATE runs SET cancel_requested_at=? WHERE id='live-1c-unaccepted'`, now.UnixNano())
	trigger := func(team, id, status string, expires time.Time) {
		t.Helper()
		var finished any
		if status == "failed" || status == "done" {
			finished = now.UnixNano()
		}
		exec(`INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,expires_at,finished_at,needs_labels,prefers_labels) VALUES (?,?,?,'trigger',1,1,?,?,?,?)`,
			team, id, status, expires.UnixNano(), finished, []byte(`[]`), []byte(`[]`))
	}
	trigger("acme", "live-1a-host", "pending", now.Add(-time.Minute))
	trigger("acme", "live-1c-unaccepted", "pending", now.Add(time.Hour))
	trigger("acme", "live-1", "pending", now.Add(-time.Minute))
	trigger("acme", "live-1e-done", "failed", now.Add(-time.Minute))
	trigger("beta", "child-2", "pending", now.Add(time.Hour))
	if st.Dialect() == store.DialectPostgres {
		exec(`ANALYZE`)
	}
}

func TestLiveRunReadsFindTheSameRunsAmongRetainedHistory(t *testing.T) {
	bothDialects(t, func(t *testing.T, target *storetest.Target) {
		st := target.Open(t)
		seedLiveRunHistory(t, st, time.Now())
		operator := st.AsOperator()

		var visited []string
		pages := 0
		for after := ""; ; pages++ {
			page, err := operator.ControllerRunsPageForTest(t.Context(), after, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			visited = append(visited, page...)
			after = page[len(page)-1][strings.Index(page[len(page)-1], "/")+1:]
		}
		if want := []string{"acme/live-1", "beta/live-2", "acme/live-3", "beta/live-4", "acme/live-5"}; !slices.Equal(visited, want) || pages != 3 {
			t.Fatalf("reconcile visited %q in %d pages, want %q in 3", visited, pages, want)
		}

		expired, err := operator.ExpiredUnitsForTest(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"acme/live-1a-host//trigger", "acme/live-1c-unaccepted//trigger"}; !slices.Equal(expired, want) {
			t.Fatalf("expired units %q, want %q", expired, want)
		}

		for team, want := range map[store.Team]store.ExecutionActivity{
			"acme": {Runs: 12, QueuedTriggers: 3},
			"beta": {Runs: 3, QueuedTriggers: 1},
		} {
			got, err := tenantOf(t, st, team).ExecutionActivity(t.Context())
			if err != nil || got != want {
				t.Fatalf("%s activity %+v, want %+v: %v", team, got, want, err)
			}
		}

		children, err := operator.UnawaitedChildrenForTest(t.Context(), 100)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"acme/child-1", "acme/child-7-parent-cancelling", "beta/child-2"}; !slices.Equal(children, want) {
			t.Fatalf("unawaited children %q, want %q", children, want)
		}
	})
}

func TestLiveRunReadsUseTheLiveRunIndexOnPostgres(t *testing.T) {
	st := storetest.OpenPostgres(t)
	seedLiveRunHistory(t, st, time.Now())
	for name, plan := range store.LiveRunPlansForTest(t, st, "acme") {
		t.Logf("%s:\n%s", name, plan)
		if name == "execution activity" {
			// safety: only the local controller counts activity, and it runs on SQLite, where its guard holds.
			continue
		}
		if index := map[string]string{
			"reconcile page": "idx_runs_live", "expired triggers": "idx_triggers_due_lease", "unawaited children": "idx_runs_reap_children",
		}[name]; !strings.Contains(plan, index+" ") {
			t.Errorf("%s does not read %s:\n%s", name, index, plan)
		}
		if strings.Contains(plan, "Seq Scan on runs") {
			t.Errorf("%s scans run history:\n%s", name, plan)
		}
	}
}

func tenantOf(t *testing.T, st *store.Store, team store.Team) *store.Tenant {
	t.Helper()
	tn, err := st.ForTeam(t.Context(), team)
	if err != nil {
		t.Fatal(err)
	}
	return tn
}
