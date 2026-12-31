package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

// hack: a job's sealed settings as a planned pipeline stores them, its timeout set in code
// and every origin key naming the job, about 800 bytes.
const plannedJobSettings = `{"concurrency":[],"timeout":{"set":true,"value":120100000000,"origin":{"layer":"pipeline_code","file":"","key":"jobs.JOB.job.timeout"}},"no_progress_timeout":{"set":true,"value":0,"origin":{"layer":"default","file":"","key":"job.no_progress_timeout"}},"approval_wait":{"set":false,"value":0,"origin":{"layer":"","file":"","key":""}},"retry":{"set":true,"value":0,"origin":{"layer":"default","file":"","key":"job.retry"}},"retry_backoff":{"set":true,"value":0,"origin":{"layer":"default","file":"","key":"job.retry_backoff"}},"memo_ttl":{"set":false,"value":0,"origin":{"layer":"","file":"","key":""}},"requires":{"set":true,"value":[],"origin":{"layer":"default","file":"","key":"requires"}},"prefers":{"set":true,"value":[],"origin":{"layer":"default","file":"","key":"prefers"}},"cores":1}`

// hack: edit changes one field of the planned settings, as a test varying them needs.
func plannedJobExecution(t testing.TB, job string, edit func(map[string]any)) []byte {
	t.Helper()
	var settings map[string]any
	if err := json.Unmarshal([]byte(strings.ReplaceAll(plannedJobSettings, "JOB", job)), &settings); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(settings)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// hack: one owned run of pending jobs that wait on an unfinished dependency, as a run's
// leaves wait on its barrier.
func ownerSnapshotScaleFixture(t testing.TB, store *Store, jobs int) (*Tenant, capability.AuthorityRef) {
	t.Helper()
	store.testOnlyExec(t, `INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1),('b',1,1) ON CONFLICT(name) DO NOTHING`)
	tenant, actor := ownerPlacementFixtureStore(t, store)
	s := tenant.s
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	s.testOnlyExec(t, `UPDATE nodes SET spec_hash='declaration'`)
	s.testOnlyExec(t, `UPDATE nodes SET execution_json=? WHERE team='a' AND run_id='run' AND node_id='job'`, plannedJobExecution(t, "job", nil))
	for i := 1; i < jobs; i++ {
		id := fmt.Sprintf("leaf-%05d", i)
		s.testOnlyExec(t, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,spec_hash,execution_json,claim_requirements,claim_context) SELECT team,run_id,?,'pending',?,spec_hash,?,claim_requirements,claim_context FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`, id, []byte(fmt.Sprintf(`{"id":%q}`, id)), plannedJobExecution(t, id, nil))
		indexFixtureUnit(t, s, "a", UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: runspec.NodeID(id)})
	}
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(runspec.Spec{Request: run.Request, Resolved: runspec.Resolved{Guards: runspec.Guards{Passed: true}}})
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, `UPDATE runs SET spec_json=?,spec_hash='spec',sealed_at=1,plan_json=?,plan_hash='plan' WHERE team='a' AND id='run'`, spec, []byte(`{}`))
	return tenant, actor.Authority
}

// hack: a store opened as the controller opens it, with its statement cache.
func openFileTestStore(t testing.TB) *Store {
	t.Helper()
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func BenchmarkOwnerSnapshotPendingJobs(b *testing.B) {
	OwnerSnapshotPendingJobs(b, openFileTestStore)
}

// OwnerSnapshotPendingJobs benchmarks an owner snapshot and its eligibility query at
// several run sizes, in the dialect open returns.
func OwnerSnapshotPendingJobs(b *testing.B, open func(testing.TB) *Store) {
	for _, state := range []string{"waiting", "dispatching"} {
		for _, jobs := range []int{150, 812, 5000} {
			b.Run(fmt.Sprint(state, "/", jobs), func(b *testing.B) {
				benchmarkOwnerSnapshot(b, open(b), state, jobs)
			})
		}
	}
}

// hack: a run whose jobs all wait on a dependency, or one midway through dispatch with a
// third finished and the rest ready at distinct instants more than the ranking window ago,
// as a backlog waiting on machine admission is.
func benchmarkOwnerSnapshot(b *testing.B, store *Store, state string, jobs int) {
	tenant, authority := ownerSnapshotScaleFixture(b, store, jobs)
	if state == "dispatching" {
		now := tenant.s.now()
		for i := 1; i < jobs; i++ {
			id := fmt.Sprintf("leaf-%05d", i)
			ready := now.Add(-10*time.Second - time.Duration(i)*time.Millisecond).UnixNano()
			if i%3 == 0 {
				tenant.s.testOnlyExec(b, `UPDATE nodes SET ready_at=?,status='done',outcome='success',finished_at=? WHERE team='a' AND run_id='run' AND node_id=?`, ready, ready, id)
			} else {
				tenant.s.testOnlyExec(b, `UPDATE nodes SET ready_at=? WHERE team='a' AND run_id='run' AND node_id=?`, ready, id)
			}
		}
	}
	{
		b.Run("snapshot", func(b *testing.B) {
			for b.Loop() {
				snapshot, err := tenant.ReadOwnerSnapshot(b.Context(), authority, "run")
				if err != nil || len(snapshot.Nodes) != jobs {
					b.Fatalf("nodes=%d: %v", len(snapshot.Nodes), err)
				}
			}
		})
		b.Run("eligibility", func(b *testing.B) {
			owner, err := tenant.s.AsOperator().ResolveAuthority(b.Context(), authority)
			if err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				tx, err := tenant.s.beginSnapshotReadTx(b.Context())
				if err != nil {
					b.Fatal(err)
				}
				if _, err := ownerAllowedTx(b.Context(), tx, owner, nil); err != nil {
					b.Fatal(err)
				}
				rollbackOrLog(tx)
			}
		})
	}
}

// Grouping jobs by placement inputs must not change any job's answer.
func TestOwnerPlacementByShapeMatchesEachJobAlone(t *testing.T) {
	OwnerPlacementByShape(t, func(t *testing.T) *Store { return openFileTestStore(t) })
}

// OwnerPlacementByShape checks, in the supplied dialect, that an owner snapshot grouping jobs
// by placement inputs gives each job the answer it gets alone.
func OwnerPlacementByShape(t *testing.T, open func(*testing.T) *Store) {
	tenant, authority := ownerSnapshotScaleFixture(t, open(t), 60)
	s := tenant.s
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	now := s.now()
	for i := 1; i < 60; i++ {
		id := fmt.Sprintf("leaf-%05d", i)
		switch i % 4 {
		case 1:
			s.testOnlyExec(t, `UPDATE nodes SET ready_at=? WHERE team='a' AND run_id='run' AND node_id=?`, now.Add(-time.Duration(i)*time.Second).UnixNano(), id)
		case 2:
			s.testOnlyExec(t, `UPDATE nodes SET execution_json=? WHERE team='a' AND run_id='run' AND node_id=?`, []byte(`{"requires":{"value":["gpu"]}}`), id)
			indexFixtureUnit(t, s, "a", UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: runspec.NodeID(id)})
		case 3:
			// hack: placed inside and past the preferred runner's 10 s hold, at distinct instants.
			placed := now.Add(-time.Duration(i%12) * 2 * time.Second)
			s.testOnlyExec(t, `UPDATE nodes SET ready_at=?,queue_started_at=? WHERE team='a' AND run_id='run' AND node_id=?`, placed.UnixNano(), placed.UnixNano(), id)
		}
	}
	ctx := WithClaimPlacement(t.Context(), ClaimPlacement{Preferences: []PlacementPreference{{Prefers: []string{"name=preferred"}, Hold: 10 * time.Second}, {}}, Liveness: time.Minute})
	// hack: a live preferred runner holds ready jobs for 10 s after they are placed.
	preferred := authorityRoot("preferred", "a")
	authorityPersist(t, s, preferred)
	if err := s.AsOperator().RecordRunnerPoll(ctx, UnitDemand{CapabilityPrefix: preferred.Prefix}); err != nil {
		t.Fatal(err)
	}
	owner, err := s.AsOperator().ResolveAuthority(ctx, authority)
	if err != nil {
		t.Fatal(err)
	}
	// hack: reads as the store clock crosses ranking windows and preference holds. Only a trigger
	// owner's host-dispatched run is projected, and ranked work is controller-dispatched, so the
	// ranking window never changes an owner's answer; the holds do, at their ends.
	previous := map[runspec.NodeRef]bool{}
	flips := 0
	for step := range 5 {
		at := now.Add(time.Duration(step) * 3 * time.Second)
		s.clock = func() time.Time { return at }
		snapshot, err := tenant.ReadOwnerSnapshot(ctx, authority, "run")
		if err != nil {
			t.Fatal(err)
		}
		tx, err := s.beginSnapshotReadTx(ctx)
		if err != nil {
			t.Fatal(err)
		}
		allowed := 0
		for _, node := range snapshot.Nodes {
			alone, err := ownerExecutionEligibleTx(ctx, tx, owner, node.Ref)
			if err != nil {
				rollbackOrLog(tx)
				t.Fatal(err)
			}
			if alone != node.OwnerExecution.Allowed {
				rollbackOrLog(tx)
				t.Fatalf("at +%s, %s: grouped answer %v, alone %v", at.Sub(now), node.Ref.NodeID, node.OwnerExecution.Allowed, alone)
			}
			if alone {
				allowed++
			}
			if was, seen := previous[node.Ref]; seen && was != alone {
				flips++
			}
			previous[node.Ref] = alone
		}
		rollbackOrLog(tx)
		if step == 0 && (allowed == 0 || allowed == len(snapshot.Nodes)) {
			t.Fatalf("%d of %d jobs allowed; the fixture must mix answers", allowed, len(snapshot.Nodes))
		}
	}
	if flips == 0 {
		t.Fatal("no job's answer changed as its hold ended; the fixture must cross a boundary")
	}
}

func TestOwnerPlacementProbeTakesMoreJobsThanSQLiteBinds(t *testing.T) {
	OwnerPlacementProbeManyJobs(t, func(t *testing.T) *Store { return openFileTestStore(t) })
}

// OwnerPlacementProbeManyJobs probes, in the supplied dialect, a job list longer than SQLite's
// limit on bound parameters, and checks it answers the named jobs as a full read does.
func OwnerPlacementProbeManyJobs(t *testing.T, open func(*testing.T) *Store) {
	tenant, authority := ownerSnapshotScaleFixture(t, open(t), 3)
	snapshot, err := tenant.ReadOwnerSnapshot(t.Context(), authority, "run")
	if err != nil {
		t.Fatal(err)
	}
	jobs := make([]runspec.NodeID, 0, 40_000)
	for i := range 40_000 - len(snapshot.Nodes) {
		jobs = append(jobs, runspec.NodeID(fmt.Sprintf("absent-%05d", i)))
	}
	for _, node := range snapshot.Nodes {
		jobs = append(jobs, node.Ref.NodeID)
	}
	probe, err := tenant.ProbeOwnerPlacement(t.Context(), authority, "run", jobs)
	if err != nil {
		t.Fatalf("probe of %d jobs: %v", len(jobs), err)
	}
	for _, node := range snapshot.Nodes {
		if probe.Allowed[node.Ref.NodeID] != node.OwnerExecution.Allowed {
			t.Fatalf("%s: probe allows %v, full read %v", node.Ref.NodeID, probe.Allowed[node.Ref.NodeID], node.OwnerExecution.Allowed)
		}
	}
}

func TestOwnerPlacementByShapeKeepsEveryPerJobInput(t *testing.T) {
	OwnerPlacementPerJobInputs(t, func(t *testing.T) *Store { return openFileTestStore(t) })
}

// OwnerPlacementPerJobInputs checks, in the supplied dialect, that jobs differing in any input
// the placement rule reads per job get the answer each gets alone: repository tier
// overrides, dispatch receipts, required labels, preferences, cores, readiness and placed
// times. Burst settings belong to the run, so every job of a run shares them.
func OwnerPlacementPerJobInputs(t *testing.T, open func(*testing.T) *Store) {
	const jobs = 48
	tenant, authority := ownerSnapshotScaleFixture(t, open(t), jobs)
	s := tenant.s
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	run.Request.Request.Placement = &runspec.RepositoryPlacement{Revision: "default", Jobs: []runspec.RepositoryJobPlacement{
		{Job: "leaf-00005", Prefer: []runspec.RepositoryTier{{Target: runspec.PlacementCloud}}},
		{Job: "leaf-00006", Prefer: []runspec.RepositoryTier{{Target: runspec.PlacementTeam}}},
		{Job: "leaf-00007", Prefer: []runspec.RepositoryTier{}},
	}}
	request, err := json.Marshal(run.Request)
	if err != nil {
		t.Fatal(err)
	}
	s.testOnlyExec(t, `UPDATE runs SET request_json=? WHERE team='a' AND id='run'`, request)
	now := s.now()
	executions := [][]byte{[]byte(`{}`), []byte(`{"requires":{"value":["gpu"]}}`), []byte(`{"requires":{"value":["name=runner"]}}`), []byte(`{"prefers":{"value":["name=elsewhere"]}}`), []byte(`{"cores":8}`), []byte(`{"cores":0.5,"prefers":{"value":["class=agent"]}}`)}
	for i := 1; i < jobs; i++ {
		id := fmt.Sprintf("leaf-%05d", i)
		ready := now.Add(-time.Duration(i%5) * 4 * time.Second)
		s.testOnlyExec(t, `UPDATE nodes SET execution_json=?,ready_at=?,queue_started_at=? WHERE team='a' AND run_id='run' AND node_id=?`, executions[i%len(executions)], ready.UnixNano(), ready.Add(-time.Duration(i%3)*time.Second).UnixNano(), id)
		indexFixtureUnit(t, s, "a", UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: runspec.NodeID(id)})
		if i%11 == 0 {
			s.testOnlyExec(t, `INSERT INTO github_actions_dispatches(receipt,team,run_id,node_id,queue_started_at,generation,approval_id,installation_id,repository_id,repository_owner_id,repository,workflow,workflow_ref,runner,policy_revision,state) VALUES (?,'a','run',?,?,0,'approval',1,1,1,'acme/repo','ci.yml','refs/heads/main','ubuntu-latest','default','accepted')`, "receipt-"+id, id, ready.UnixNano())
		}
	}
	ctx := WithClaimPlacement(t.Context(), ClaimPlacement{Preferences: []PlacementPreference{{Prefers: []string{"name=preferred"}, Hold: 10 * time.Second}, {}}, Liveness: time.Minute})
	snapshot, err := tenant.ReadOwnerSnapshot(ctx, authority, "run")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := s.AsOperator().ResolveAuthority(ctx, authority)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginSnapshotReadTx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	answers := map[bool]int{}
	for _, node := range snapshot.Nodes {
		alone, err := ownerExecutionEligibleTx(ctx, tx, owner, node.Ref)
		if err != nil {
			t.Fatal(err)
		}
		if alone != node.OwnerExecution.Allowed {
			t.Fatalf("%s: grouped answer %v, alone %v", node.Ref.NodeID, node.OwnerExecution.Allowed, alone)
		}
		answers[alone]++
	}
	if answers[true] == 0 || answers[false] == 0 {
		t.Fatalf("answers %v; the fixture must mix them", answers)
	}
}
