package store

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

func TestOwnerSnapshotPlacementWorkDoesNotMultiplyByJobCount(t *testing.T) {
	tenant, actor := ownerPlacementFixture(t)
	s := tenant.s
	s.claimProfiles = claimProfileFake{profile: match.Profile{}}
	rewriteSchemaExec(t, s.db, `UPDATE nodes SET spec_hash='declaration'`)
	want := map[runspec.NodeID]bool{"job": true}
	for i := 0; i < 199; i++ {
		id := fmt.Sprintf("wide-%03d", i)
		execution := []byte(`{"concurrency":[{"group":"shared","scope":"global","capacity":1,"cost":1,"on_limit":"queue"}]}`)
		want[runspec.NodeID(id)] = i%3 != 0
		if i%3 == 0 {
			execution = []byte(`{"requires":{"value":["gpu"]}}`)
		}
		rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,spec_hash,execution_json,claim_requirements,claim_context) SELECT team,run_id,?,'pending',?,'declaration',?,claim_requirements,claim_context FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`, id, []byte(fmt.Sprintf(`{"id":%q}`, id)), execution)
		indexFixtureUnit(t, s, "a", UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: runspec.NodeID(id)})
	}
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(runspec.Spec{Request: run.Request, Resolved: runspec.Resolved{Args: map[string]string{"payload": strings.Repeat("x", 164000)}, Guards: runspec.Guards{Passed: true}}})
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, `UPDATE runs SET spec_json=?,spec_hash='spec',sealed_at=1,plan_json=x'7b7d',plan_hash='plan' WHERE team='a' AND id='run'`, spec)
	trace := countClaimVisits(t, s, func(string) {}, nil)
	trace.allStatements = true
	trace.enabled = true
	snapshot, err := tenant.ReadOwnerSnapshot(t.Context(), actor.Authority, "run")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Nodes) != 200 {
		t.Fatalf("nodes=%d", len(snapshot.Nodes))
	}
	for _, node := range snapshot.Nodes {
		if node.OwnerExecution == nil || node.OwnerExecution.Allowed != want[node.Ref.NodeID] {
			t.Fatalf("wrong placement for %s", node.Ref.NodeID)
		}
	}
	placementReads, queueReads := 0, 0
	for _, statement := range trace.statements {
		if strings.Contains(statement.query, "work_input AS MATERIALIZED") {
			placementReads++
		}
		if strings.Contains(statement.query, "FROM concurrency_waiters") {
			queueReads++
		}
	}
	if placementReads != 1 || queueReads != 1 {
		t.Fatalf("200 jobs sharing one group used %d placement and %d wait queue reads", placementReads, queueReads)
	}
}

func TestOwnerSnapshotPlacementDecodesRunSpecOncePerRun(t *testing.T) {
	specReads := func(jobs int) int64 {
		tenant, actor := ownerPlacementFixture(t)
		s := tenant.s
		s.claimProfiles = claimProfileFake{profile: match.Profile{}}
		for i := 1; i < jobs; i++ {
			id := fmt.Sprintf("wide-%03d", i)
			rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,spec_hash,execution_json,claim_requirements,claim_context) SELECT team,run_id,?,'pending',?,spec_hash,execution_json,claim_requirements,claim_context FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`, id, []byte(fmt.Sprintf(`{"id":%q}`, id)))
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
		rewriteSchemaExec(t, s.db, `UPDATE runs SET spec_json=?,spec_hash='spec',sealed_at=1,plan_json=x'7b7d',plan_hash='plan' WHERE team='a' AND id='run'`, spec)
		var reads atomic.Int64
		probe := fmt.Sprintf("spec_read_probe_%x", time.Now().UnixNano())
		if err := sqlite.RegisterScalarFunction(probe, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			reads.Add(1)
			return args[0], nil
		}); err != nil {
			t.Fatal(err)
		}
		trace := countClaimVisits(t, s, func(string) {}, nil)
		trace.enabled = true
		snapshot, err := tenant.ReadOwnerSnapshot(t.Context(), actor.Authority, "run")
		if err != nil || len(snapshot.Nodes) != jobs {
			t.Fatalf("owner snapshot nodes=%d: %v", len(snapshot.Nodes), err)
		}
		trace.enabled = false
		for _, statement := range trace.statements {
			if !strings.Contains(statement.query, "work_input AS MATERIALIZED") {
				continue
			}
			rows, err := s.db.QueryContext(t.Context(), strings.ReplaceAll(statement.query, "r.spec_json", probe+"(r.spec_json)"), statement.args...)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatal(err)
			}
		}
		return reads.Load()
	}
	one, wide := specReads(1), specReads(200)
	if one == 0 {
		t.Fatal("placement replay never read the run spec")
	}
	if wide != one {
		t.Fatalf("placement read the run spec %d times for 200 jobs and %d times for one; want reads independent of job count", wide, one)
	}
}
