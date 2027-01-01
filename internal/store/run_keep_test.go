package store_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/internal/storetest"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type keepModelRun struct {
	id, pipeline, branch, status        string
	finished                            int64
	retryOf, parent, replayOf           string
	pinned, pipelinePin, undelivered    bool
	pendingDelivery, claimed, uploading bool
}

func (r keepModelRun) live() bool { return r.status == "pending" || r.status == "running" }

// safety: keepModel decides independently of the store which runs automatic retention must keep.
func keepModel(runs []keepModelRun) map[string]bool {
	byID := map[string]keepModelRun{}
	dependents := map[string][]string{}
	for _, r := range runs {
		byID[r.id] = r
		for _, source := range []string{r.retryOf, r.parent, r.replayOf} {
			if source != "" {
				dependents[source] = append(dependents[source], r.id)
			}
		}
	}
	newer := func(a, b keepModelRun) bool {
		return a.finished > b.finished || (a.finished == b.finished && a.id > b.id)
	}
	keep := map[string]bool{}
	for _, r := range runs {
		// safety: undelivered effects and webhook deliveries are seeded but never hold a run past the age limit.
		if r.live() || r.pinned || r.pipelinePin || r.claimed || r.uploading {
			keep[r.id] = true
			continue
		}
		lastFinished, lastSuccess := true, r.status == "success"
		for _, s := range runs {
			if s.live() || s.id == r.id || s.pipeline != r.pipeline || s.branch != r.branch || !newer(s, r) {
				continue
			}
			lastFinished = false
			if s.status == "success" {
				lastSuccess = false
			}
		}
		if lastFinished || lastSuccess {
			keep[r.id] = true
			continue
		}
		seen := map[string]bool{r.id: true}
		for up := r.parent; up != "" && !seen[up]; up = byID[up].parent {
			seen[up] = true
			if byID[up].live() {
				keep[r.id] = true
			}
		}
		for frontier := dependents[r.id]; len(frontier) > 0 && !keep[r.id]; {
			var next []string
			for _, id := range frontier {
				if seen[id] {
					continue
				}
				seen[id] = true
				if byID[id].live() {
					keep[r.id] = true
				}
				next = append(next, dependents[id]...)
			}
			frontier = next
		}
	}
	return keep
}

func randomKeepGraph(random *rand.Rand, prefix string, n int, old time.Time) []keepModelRun {
	statuses := []string{"success", "success", "failed", "cancelled", "dry_run", "running", "pending"}
	runs := make([]keepModelRun, n)
	for i := range runs {
		r := keepModelRun{
			id:       fmt.Sprintf("%s-run-%03d", prefix, i),
			pipeline: []string{"build", "deploy"}[random.IntN(2)],
			branch:   []string{"", "main", "feature"}[random.IntN(3)],
			status:   statuses[random.IntN(len(statuses))],
		}
		if !r.live() {
			// safety: equal finish times exercise the id tiebreak.
			r.finished = old.Add(time.Duration(random.IntN(n/2)) * time.Minute).UnixNano()
		}
		if i > 0 && random.IntN(4) == 0 {
			r.retryOf = runs[random.IntN(i)].id
		}
		if i > 0 && random.IntN(5) == 0 {
			r.parent = runs[random.IntN(i)].id
		}
		if i > 0 && random.IntN(12) == 0 {
			r.replayOf = runs[random.IntN(i)].id
		}
		if !r.live() {
			r.pinned = random.IntN(15) == 0
			r.undelivered = random.IntN(15) == 0
			r.pendingDelivery = random.IntN(20) == 0
			r.claimed = random.IntN(25) == 0
			r.uploading = random.IntN(25) == 0
		}
		runs[i] = r
	}
	if random.IntN(2) == 0 {
		for i := range runs {
			if runs[i].status == "success" {
				runs[i].pipelinePin = true
				break
			}
		}
	}
	return runs
}

func storeKeepGraph(t *testing.T, st *store.Store, team string, runs []keepModelRun) {
	t.Helper()
	retirementTeam(t, st, team)
	retirementExec(t, st, `INSERT INTO run_event_subscriptions(team,id,url,event_types,secret,created_principal,created_at,updated_at) VALUES (?,'hook','https://hooks.invalid','[]','secret','account',1,1)`, team)
	for i, r := range runs {
		var finished any
		if !r.live() {
			finished = r.finished
		}
		var parent any
		if r.parent != "" {
			parent = r.parent
		}
		retirementExec(t, st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,retry_of,parent_run_id,replay_of_run_id,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES (?,?,?,?,?,?,'request',1,'gh:1',?,?,?,?,'host','execute','account',1,?,'r30',30)`,
			team, r.id, i+1, r.pipeline, r.status, []byte(`{}`), r.branch, r.retryOf, parent, r.replayOf, finished)
		if r.pinned {
			retirementExec(t, st, `INSERT INTO run_pins(team,run_id,pinned_by,pinned_at) VALUES (?,?,'account',1)`, team, r.id)
		}
		if r.pipelinePin {
			retirementExec(t, st, `INSERT INTO pipeline_success_pins(team,pipeline,run_id,finished_at) VALUES (?,?,?,?)`, team, r.pipeline, r.id, r.finished)
		}
		if r.undelivered {
			retirementExec(t, st, `INSERT INTO run_effects(team,run_id,effect,desired_state,desired_rev,next_at) VALUES (?,?,'github_check','success',1,1)`, team, r.id)
		}
		if r.pendingDelivery {
			retirementExec(t, st, `INSERT INTO run_event_deliveries(team,subscription_id,event_id,run_id,event_type,body,state,next_at,deadline_at,created_at) VALUES (?,'hook',?,?,'run.finished',?,'pending',1,1,1)`, team, "event-"+r.id, r.id, []byte(`{}`))
		}
		if r.claimed {
			retirementExec(t, st, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,claimed_by,capability_prefix,lease_expires_at,generation,started_at,attempt) VALUES (?,?,'job','running',?,?,'runner','cap',1,1,1,1)`, team, r.id, []byte(`{}`), []byte(`{}`))
		}
		if r.uploading {
			retirementExec(t, st, `INSERT INTO uploads(id,team,run_id,store,size,provenance,expires_at,uploader_kind,digest,node_id,attempt,generation,uploader_principal,capability_prefix,repo_key,ref_scope)
VALUES (?,?,?,'blob',1,'local',?,'job','digest','job',1,1,'account','cap','gh:1','main')`, "upload-"+r.id, team, r.id, time.Now().Add(time.Hour).UnixNano())
		}
	}
}

func remainingRuns(t *testing.T, st *store.Store, team string) map[string]bool {
	t.Helper()
	rows, err := st.DB().Query(storetest.Rebind(st, `SELECT id FROM runs WHERE team=?`), team)
	if err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left[id] = true
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return left
}

func TestRetentionNeverSelectsAKeptRunInRandomRunGraphs(t *testing.T) {
	graphs := 40
	if testing.Short() {
		graphs = 8
	}
	st := storetest.Open(t)
	setRunRetentionDays(t, st, 1)
	old := time.Now().Add(-30 * 24 * time.Hour)
	for seed := range graphs {
		team := fmt.Sprintf("graph%02d", seed)
		random := rand.New(rand.NewPCG(uint64(seed), 7))
		runs := randomKeepGraph(random, team, 30+random.IntN(40), old)
		storeKeepGraph(t, st, team, runs)
		keep := keepModel(runs)
		if _, _, err := driveRetirement(t, st, nil, -1); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		left := remainingRuns(t, st, team)
		for _, r := range runs {
			if keep[r.id] && !left[r.id] {
				t.Errorf("seed %d: retention deleted kept run %+v", seed, r)
			}
			if !keep[r.id] && left[r.id] {
				t.Errorf("seed %d: retention left unkept run %+v", seed, r)
			}
		}
	}
}

// safety: retirableRetrySource stores a finished run past a 30-day retention with a newer run on its branch, so nothing
// but a retry started from it keeps it.
func retirableRetrySource(t *testing.T) (*store.Store, *store.Tenant, store.RunRow) {
	t.Helper()
	st := storetest.Open(t, store.WithPolicies(sealStorePolicies))
	tenant, source := seedRetirableRetrySource(t, st)
	return st, tenant, source
}

func seedRetirableRetrySource(t *testing.T, st *store.Store) (*store.Tenant, store.RunRow) {
	t.Helper()
	ctx := t.Context()
	tenant, finish := runCompletionFixture(t, st)
	if _, err := tenant.FinishRunAndUnit(ctx, finish); err != nil {
		t.Fatal(err)
	}
	source, err := tenant.ReadRun(ctx, string(finish.Unit.RunID))
	if err != nil {
		t.Fatal(err)
	}
	retirementExec(t, st, `UPDATE runs SET finished_at=? WHERE team=? AND id=?`, time.Now().Add(-60*24*time.Hour).UnixNano(), string(tenant.Team()), source.ID)
	retirementExec(t, st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
SELECT team,'newer',number+1000,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,?,'r30',30 FROM runs WHERE team=? AND id=?`, time.Now().UnixNano(), string(tenant.Team()), source.ID)
	retirementExec(t, st, `UPDATE pipeline_success_pins SET run_id='newer',finished_at=? WHERE team=?`, time.Now().UnixNano(), string(tenant.Team()))
	setRunRetentionDays(t, st, 30)
	return tenant, source
}

func TestRetentionRetiresARetrySourceNobodyRetries(t *testing.T) {
	st, tenant, source := retirableRetrySource(t)
	if _, retired, err := driveRetirement(t, st, nil, -1); err != nil || !slices.Equal(retired, []string{source.ID}) {
		t.Fatalf("retired %v, keeping the source for %v: %v", retired, store.RunKeepReasonsForTest(t, st, tenant.Team(), source.ID), err)
	}
	if _, err := tenant.AdmitRun(t.Context(), store.IntakeRequest{RetryMode: "all", Authority: source.Request.AuthorityRef, Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.ID}}}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retry of a deleted run = %v, want not found", err)
	}
}

func sourceEvents(t *testing.T, st *store.Store, team, id string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(storetest.Rebind(st, `SELECT COUNT(*) FROM events WHERE team=? AND run_id=?`), team, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestARetryAndRetentionOrderedEitherWayNeverLoseTheRetrysSource(t *testing.T) {
	for _, order := range []string{"retry first", "mark first"} {
		t.Run(order, func(t *testing.T) {
			st, tenant, source := retirableRetrySource(t)
			team := string(tenant.Team())
			for seq := 100; seq < 105; seq++ {
				retirementExec(t, st, `INSERT INTO events(team,run_id,seq,kind,ts) VALUES (?,?,?,'log',1)`, team, source.ID, seq)
			}
			before := sourceEvents(t, st, team, source.ID)
			retry := func() error {
				_, err := tenant.AdmitRun(t.Context(), store.IntakeRequest{RetryMode: "all", Authority: source.Request.AuthorityRef, Request: runspec.Request{Lineage: runspec.Lineage{RetryOf: source.ID}}})
				return err
			}
			if order == "retry first" {
				if err := retry(); err != nil {
					t.Fatalf("retry: %v", err)
				}
			}
			marked, err := st.AsOperator().MarkExpiredRuns(t.Context(), 100)
			if err != nil {
				t.Fatal(err)
			}
			if order == "retry first" {
				if len(marked) != 0 {
					t.Fatalf("marked %+v while a live retry reads from its source", marked)
				}
				if _, _, err := driveRetirement(t, st, nil, -1); err != nil {
					t.Fatal(err)
				}
				if after := sourceEvents(t, st, team, source.ID); after != before || !remainingRuns(t, st, team)[source.ID] {
					t.Fatalf("the retry's source kept %d of its %d events", after, before)
				}
				return
			}
			if len(marked) != 1 || marked[0].RunID != source.ID {
				t.Fatalf("marked %+v, want the expired source", marked)
			}
			var refusal *apierr.Error
			if err := retry(); !errors.As(err, &refusal) || refusal.Code != apierr.Conflict || !strings.Contains(refusal.Message, "start a new run") {
				t.Fatalf("retry of a marked source = %v, want the retention conflict", err)
			}
			if _, _, err := driveRetirement(t, st, nil, -1); err != nil {
				t.Fatal(err)
			}
			if remainingRuns(t, st, team)[source.ID] || sourceEvents(t, st, team, source.ID) != 0 {
				t.Fatal("the marked source was not deleted whole after its retry was refused")
			}
		})
	}
}

func TestMarkingSkipsARunAnotherTransactionHoldsOnPostgres(t *testing.T) {
	st := storetest.NewPostgres(t).Open(t, store.WithPolicies(sealStorePolicies))
	tenant, source := seedRetirableRetrySource(t, st)
	held, err := st.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()
	var id string
	if err := held.QueryRow(`SELECT id FROM runs WHERE team=$1 AND id=$2 FOR UPDATE`, string(tenant.Team()), source.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	marked, err := st.AsOperator().MarkExpiredRuns(t.Context(), 100)
	if err != nil || len(marked) != 0 {
		t.Fatalf("marked %+v while another transaction held the run: %v", marked, err)
	}
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	if marked, err := st.AsOperator().MarkExpiredRuns(t.Context(), 100); err != nil || len(marked) != 1 {
		t.Fatalf("marked %+v once the run was free: %v", marked, err)
	}
}

func TestUndeliveredEffectsAndWebhooksDoNotHoldAnExpiredRun(t *testing.T) {
	st := storetest.Open(t, store.WithPolicies(sealStorePolicies))
	ctx := t.Context()
	tenant, finish := runCompletionFixture(t, st)
	if _, err := tenant.FinishRunAndUnit(ctx, finish); err != nil {
		t.Fatal(err)
	}
	team, id := tenant.Team(), string(finish.Unit.RunID)
	retirementExec(t, st, `UPDATE runs SET finished_at=? WHERE team=? AND id=?`, time.Now().Add(-2*24*time.Hour).UnixNano(), string(team), id)
	retirementExec(t, st, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
SELECT team,'newer',number+1000,pipeline,'success',request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,?,'r30',30 FROM runs WHERE team=? AND id=?`, time.Now().UnixNano(), string(team), id)
	retirementExec(t, st, `UPDATE pipeline_success_pins SET run_id='newer' WHERE team=?`, string(team))
	retirementExec(t, st, `INSERT INTO run_event_subscriptions(team,id,url,event_types,secret,created_principal,created_at,updated_at) VALUES (?,'hook','https://hooks.invalid','[]','secret','account',1,1)`, string(team))
	retirementExec(t, st, `INSERT INTO run_event_deliveries(team,subscription_id,event_id,run_id,event_type,body,state,next_at,deadline_at,created_at) VALUES (?,'hook','finished',?,'run.finished',?,'pending',1,?,1)`, string(team), id, []byte(`{}`), time.Now().Add(-24*time.Hour).UnixNano())
	var pending int
	if err := st.DB().QueryRow(storetest.Rebind(st, `SELECT COUNT(*) FROM run_effects WHERE team=? AND run_id=? AND delivered_rev<desired_rev`), string(team), id).Scan(&pending); err != nil || pending == 0 {
		t.Fatalf("undelivered effects after finish = %d: %v", pending, err)
	}
	if reasons := store.RunKeepReasonsForTest(t, st, team, id); len(reasons) != 0 {
		t.Fatalf("a run past the age limit with only undelivered effects and an expired webhook is kept for %v", reasons)
	}
	setRunRetentionDays(t, st, 1)
	if _, retired, err := driveRetirement(t, st, nil, -1); err != nil || !slices.Equal(retired, []string{id}) {
		t.Fatalf("retired %v: %v", retired, err)
	}
}
