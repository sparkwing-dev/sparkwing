package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

func TestRunViewExplainsUnclaimedGroupWait(t *testing.T) {
	tests := []struct {
		name, scope, identity, policy, jobChange, want string
		hostOnly, missingLabel, fifo, blocked          bool
		triggerDeadline                                string
	}{
		{name: "global", scope: "global", blocked: true},
		{name: "no execution deadline", scope: "global", triggerDeadline: "none", blocked: true},
		{name: "expired execution deadline", scope: "global", triggerDeadline: "expired"},
		{name: "earlier runnable waiter", scope: "global", fifo: true, blocked: true},
		{name: "run", scope: "run", identity: "run", blocked: true},
		{name: "different run", scope: "run", identity: "other"},
		{name: "box", scope: "box", identity: "runner", hostOnly: true, blocked: true},
		{name: "expired host execution deadline", scope: "box", identity: "runner", hostOnly: true, triggerDeadline: "expired", want: "waiting: the machine hosting this run cannot execute this job"},
		{name: "different box", scope: "box", identity: "other", hostOnly: true},
		{name: "unknown box", scope: "box", identity: "runner"},
		{name: "ineligible host", scope: "global", hostOnly: true, missingLabel: true, want: "waiting: requires runner labels gpu"},
		{name: "unmet dependency", scope: "global", jobChange: "ready_at=NULL", want: "waiting for a runner to pick up this run"},
		{name: "future readiness", scope: "global", jobChange: "ready_at=9223372036854775807", want: "waiting for its scheduled start at 2262-04-11T23:47:16Z"},
		{name: "cancelled", scope: "global", jobChange: "cancel_requested_at=1", want: "cancellation requested, waiting to be cancelled"},
		{name: "already expired", scope: "global", jobChange: "group_wait_started_at=1"},
		{name: "existing reason", scope: "global", jobChange: "status_detail='paused'", want: "paused"},
		{name: "claimed", scope: "global", jobChange: "claimed_by='runner',capability_prefix='claimed',generation=1,lease_expires_at=9223372036854775807", want: "unknown: a runner claimed this job, and nothing recorded says what holds it"},
		{name: "skip policy", scope: "global", policy: onLimitSkip},
		{name: "fail policy", scope: "global", policy: onLimitFail},
		{name: "cancel others policy", scope: "global", policy: onLimitCancelOthers},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, demand := unitClaimFixture(t)
			tenant := &Tenant{s: s, team: "a"}
			dispatch := runspec.DispatchController
			if tt.hostOnly {
				dispatch = runspec.DispatchHost
			}
			request := sealWith(t, runspec.SealedRequest{Request: runspec.Request{
				Mode: runspec.IntakeExecute, Dispatch: dispatch,
				Git: runspec.Git{Repository: runspec.Repository{Key: "gh:1", Display: "https://github.com/acme/repo"}},
			}}, assertedProvenance(t, "ci", "", ""))
			rewriteSchemaExec(t, s.db, `UPDATE runs SET request_json=?`, request)
			holder, err := s.AsOperator().ClaimUnit(t.Context(), demand)
			if err != nil {
				t.Fatal(err)
			}
			if tt.hostOnly {
				demand.Target = &UnitRef{Kind: capability.UnitTrigger, RunID: "run"}
				if _, err := s.AsOperator().ClaimUnit(t.Context(), demand); err != nil {
					t.Fatal(err)
				}
				s.claimProfiles = claimProfileFake{profile: match.Profile{Labels: demand.Labels}}
			}
			key := runspec.ConcurrencyKey("job", tt.scope, tt.identity, "private-name")
			rewriteSchemaExec(t, s.db, `INSERT INTO concurrency_entries(team,key,capacity,updated_at) VALUES('a',?,1,1)`, key)
			expires := s.now().Add(time.Hour).UnixNano()
			if tt.fifo {
				rewriteSchemaExec(t, s.db, `INSERT INTO concurrency_waiters(team,key,holder_id,run_id,node_id,arrived_at,lease_expires_at,cost,declared_capacity,generation,policy) VALUES('a',?,'run/job','run','job',1,?,1,1,?,'queue')`, key, expires, holder.Award.Generation)
			} else {
				rewriteSchemaExec(t, s.db, `INSERT INTO concurrency_holders(team,key,holder_id,run_id,node_id,claimed_at,lease_expires_at,cost,declared_capacity,generation) VALUES('a',?,'run/job','run','job',1,?,1,1,?)`, key, expires, holder.Award.Generation)
			}
			timeout := int64(time.Minute / time.Millisecond)
			execution := runspec.JobExecutionSettings{Concurrency: []runspec.Concurrency{
				{Group: "private-name", Scope: tt.scope, Capacity: 2, Cost: 1, OnLimit: tt.policy, QueueTimeoutMS: &timeout},
			}}
			if tt.missingLabel {
				execution.Requires.Optional = runspec.Optional[[]string]{Set: true, Value: []string{"gpu"}}
			}
			body, err := json.Marshal(execution)
			if err != nil {
				t.Fatal(err)
			}
			rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES('a','run','waiting','pending',1,?,?)`, []byte(`{"id":"waiting"}`), body)
			indexFixtureUnit(t, s, "a", UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "waiting"})
			if tt.jobChange != "" {
				rewriteSchemaExec(t, s.db, `UPDATE nodes SET `+tt.jobChange+` WHERE node_id='waiting'`)
			}
			switch tt.triggerDeadline {
			case "none":
				rewriteSchemaExec(t, s.db, `UPDATE triggers SET expires_at=NULL`)
			case "expired":
				rewriteSchemaExec(t, s.db, `UPDATE triggers SET expires_at=?`, s.now().UnixNano())
			}
			read := func() string {
				t.Helper()
				view, err := tenant.ReadRunView(t.Context(), "run")
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range view.Snapshot.Nodes {
					if row.Ref.NodeID == "waiting" {
						return row.StatusDetail
					}
				}
				t.Fatal("missing job")
				return ""
			}
			const behind = "waiting behind other jobs of this run, which starts only as many jobs at once as its machine and --workers allow"
			want := waitingToBeClaimed
			switch {
			case tt.blocked:
				want = "waiting for concurrency group capacity (" + tt.scope + " scope)"
			case tt.want != "":
				want = tt.want
			case tt.hostOnly:
				want = behind
			}
			if detail := read(); detail != want && (tt.want == "" || !strings.HasPrefix(detail, tt.want)) {
				t.Fatalf("status detail = %q, want %q", detail, want)
			}
			if !tt.blocked {
				return
			}
			var persisted string
			var untimed bool
			if err := s.db.QueryRow(`SELECT status_detail,group_wait_started_at IS NULL FROM nodes WHERE node_id='waiting'`).Scan(&persisted, &untimed); err != nil || persisted != "" || !untimed {
				t.Fatalf("status read persisted detail %q or started a wait timer (untimed=%t): %v", persisted, untimed, err)
			}
			rewriteSchemaExec(t, s.db, `DELETE FROM concurrency_holders WHERE team='a' AND key=?`, key)
			rewriteSchemaExec(t, s.db, `DELETE FROM concurrency_waiters WHERE team='a' AND key=?`, key)
			want = waitingToBeClaimed
			if tt.hostOnly {
				want = behind
			}
			if detail := read(); detail != want {
				t.Fatalf("status detail after release = %q, want %q", detail, want)
			}
		})
	}
}

func TestRunPageSharesGroupReadsAcrossJobsAndRuns(t *testing.T) {
	s, demand := unitClaimFixture(t)
	head, err := s.AsOperator().ClaimUnit(t.Context(), demand)
	if err != nil {
		t.Fatal(err)
	}
	tenant := &Tenant{s: s, team: "a"}
	request := sealWith(t, runspec.SealedRequest{Request: runspec.Request{Mode: runspec.IntakeExecute, Dispatch: runspec.DispatchController}}, assertedProvenance(t, "ci", "", ""))
	rewriteSchemaExec(t, s.db, `UPDATE runs SET request_json=?`, request)
	execution := []byte(`{"concurrency":[{"group":"shared","scope":"global","capacity":1,"cost":1}]}`)
	rewriteSchemaExec(t, s.db, `UPDATE nodes SET execution_json=?`, execution)
	rewriteSchemaExec(t, s.db, `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<200)
		INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json)
		SELECT 'a','run','job-'||n,'pending',1,?,? FROM seq`, []byte(`{}`), execution)
	rewriteSchemaExec(t, s.db, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
		SELECT team,'second',2,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days FROM runs WHERE team='a' AND id='run'`)
	rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES('a','second','job','pending',1,?,?)`, []byte(`{"id":"job"}`), execution)
	key := runspec.ConcurrencyKey("job", "global", "", "shared")
	rewriteSchemaExec(t, s.db, `INSERT INTO concurrency_entries(team,key,capacity,updated_at) VALUES('a',?,1,1)`, key)
	rewriteSchemaExec(t, s.db, `INSERT INTO concurrency_waiters(team,key,holder_id,run_id,node_id,arrived_at,lease_expires_at,cost,declared_capacity,generation,policy)
		VALUES('a',?,'run/job','run','job',1,?,1,1,?,'queue')`, key, s.now().Add(time.Hour).UnixNano(), head.Award.Generation)
	reader := authorityRoot(demand.CapabilityPrefix, "a")
	auth := capability.Authorized{
		Principal: capability.Principal{Class: capability.CredentialBearer, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: reader.Prefix}, Capability: reader},
		Target:    capability.Target{Team: "a"},
		Access:    capability.AccessRule{Binding: capability.BindNone},
	}
	trace := countClaimVisits(t, s, func(string) {}, nil)
	trace.allStatements = true
	trace.enabled = true
	page, err := tenant.ListRunPage(t.Context(), auth, RunPageQuery{Through: 2, Limit: 2}, func(RunView) bool { return true })
	views := page.Views
	if err != nil || len(views) != 2 || len(views[0].Snapshot.Nodes) != 1 || len(views[1].Snapshot.Nodes) != 201 {
		t.Fatalf("expected both runs with 202 jobs: got %d runs, error %v", len(views), err)
	}
	const waiting = "waiting for concurrency group capacity (global scope)"
	for _, view := range views {
		for _, node := range view.Snapshot.Nodes {
			if node.ClaimedBy == "" && node.StatusDetail != waiting {
				t.Fatalf("%s/%s status detail = %q, want %q", view.Snapshot.Run.ID, node.Ref.NodeID, node.StatusDetail, waiting)
			}
		}
	}
	for table, want := range map[string]int{"concurrency_entries": 1, "concurrency_holders": 1, "concurrency_waiters": 3} {
		var reads int
		for _, statement := range trace.statements {
			if strings.Contains(statement.query, "FROM "+table) {
				reads++
			}
		}
		if reads != want {
			t.Errorf("%s reads across two runs sharing one group = %d, want %d", table, reads, want)
		}
	}
	trace.enabled = false
	rewriteSchemaExec(t, s.db, `DELETE FROM concurrency_waiters WHERE team='a' AND key=?`, key)
	view, err := tenant.ReadRunView(t.Context(), "second")
	if err != nil || len(view.Snapshot.Nodes) != 1 || view.Snapshot.Nodes[0].StatusDetail != waitingToBeClaimed {
		t.Fatalf("later snapshot kept the released wait: %+v, %v", view.Snapshot.Nodes, err)
	}
}

func TestJobWaitReadsStayFlatAsJobsGrow(t *testing.T) {
	statements := func(jobs int) int {
		s, demand := unitClaimFixture(t)
		if _, err := s.AsOperator().ClaimUnit(t.Context(), demand); err != nil {
			t.Fatal(err)
		}
		for i, columns := range []string{`'pending',1,NULL,'',0,NULL,NULL,0`, `'pending',NULL,NULL,'',0,NULL,NULL,0`, `'pending',NULL,'runner','claim',1,9223372036854775807,NULL,0`, `'running',NULL,'runner','claim',1,9223372036854775807,1,1`} {
			rewriteSchemaExec(t, s.db, `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<?)
				INSERT INTO nodes(team,run_id,node_id,status,ready_at,claimed_by,capability_prefix,generation,lease_expires_at,started_at,attempt,spec_json,execution_json)
				SELECT 'a','run','job-'||?||'-'||n,`+columns+`,?,? FROM seq`, jobs, i, []byte(`{}`), []byte(`{}`))
		}
		trace := countClaimVisits(t, s, func(string) {}, nil)
		trace.allStatements, trace.enabled = true, true
		if _, err := (&Tenant{s: s, team: "a"}).ReadRunView(t.Context(), "run"); err != nil {
			t.Fatal(err)
		}
		return len(trace.statements)
	}
	few, many := statements(1), statements(100)
	if few != many {
		t.Fatalf("a run view made %d statements for 1 job of each kind and %d for 100", few, many)
	}
}
