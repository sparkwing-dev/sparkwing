package controller

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestOwnerExpansionHTTPDerivesSourceAuthority(t *testing.T) {
	for _, report := range []struct {
		name, body string
		state      runstate.ExpansionState
	}{
		{"success", `{"source_generation":3,"body":{"jobs":[]},"registration":{"version":1}}`, runstate.ExpansionAccepted},
		{"failure", `{"source_generation":3,"failure":{"code":"sdk_error","message":"generator failed"}}`, runstate.ExpansionFailed},
	} {
		t.Run(report.name, func(t *testing.T) {
			now := time.Now().UTC()
			engine, tenant := engineRuntimeStore(t, teststore.WithClock(func() time.Time { return now }))
			owner := engineRuntimeClaim(t, engine, capability.UnitTrigger)
			raw := nativeClaimPresentation(t, engine, owner)
			run, err := tenant.ReadRun(t.Context(), "run")
			if err != nil {
				t.Fatal(err)
			}
			spec, err := json.Marshal(runspec.Spec{Version: 1, Declarations: runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion}, Request: run.Request, Resolved: runspec.Resolved{Guards: runspec.Guards{Passed: true}}})
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, engine.Store, `UPDATE runs SET plan_json=?,plan_hash='plan',sealed_at=1,spec_json=?,spec_hash='spec'`, []byte(`{"jobs":[{"id":"job","closures":{"generate":["group"]}}]}`), spec)
			engineSQL(t, engine.Store, `INSERT INTO nodes(team,run_id,node_id,status,outcome,generation,attempt,finished_at,expansion,spec_json,execution_json) VALUES ('a','run','job','done','success',3,2,1,'expected',?,?)`, []byte(`{"id":"job","closures":{"generate":["group"]}}`), []byte(`{}`))
			server := New(engine.Store, nil)
			for range 2 {
				engineClaimHTTP(t, server.Handler(), raw, "POST", "/api/v1/runs/run/jobs/job/expansion", report.body, 200)
			}
			node, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "job"})
			if err != nil || node.Expansion != report.state || node.Attempt != 2 || node.Generation != 3 {
				t.Fatalf("expansion source changed: %+v %v", node, err)
			}
			engineClaimHTTP(t, server.Handler(), raw, "POST", "/api/v1/runs/run/jobs/job/expansion", `{"source_generation":4,"failure":{"code":"sdk_error","message":"wrong source"}}`, 409)
		})
	}
}

// A failed-only retry copies a successful generator source without claiming it,
// so the copy is done at attempt 0 and generation 0 and still owes its expansion.
func TestOwnerExpansionHTTPAcceptsRetryMaterializedSourceAtGenerationZero(t *testing.T) {
	for _, source := range []struct {
		name, status, outcome string
		finished              any
		accepted              bool
	}{
		{"materialized", "done", "success", 1, true},
		{"unclaimed", "pending", "", nil, false},
	} {
		t.Run(source.name, func(t *testing.T) {
			engine, tenant := engineRuntimeStore(t)
			owner := engineRuntimeClaim(t, engine, capability.UnitTrigger)
			raw := nativeClaimPresentation(t, engine, owner)
			run, err := tenant.ReadRun(t.Context(), "run")
			if err != nil {
				t.Fatal(err)
			}
			spec, err := json.Marshal(runspec.Spec{Version: 1, Declarations: runspec.CheckoutDeclarations{Version: runspec.CheckoutDeclarationsVersion}, Request: run.Request, Resolved: runspec.Resolved{Guards: runspec.Guards{Passed: true}}})
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, engine.Store, `UPDATE runs SET plan_json=?,plan_hash='plan',sealed_at=1,spec_json=?,spec_hash='spec'`, []byte(`{"jobs":[{"id":"job","closures":{"generate":["group"]}}]}`), spec)
			engineSQL(t, engine.Store, `INSERT INTO nodes(team,run_id,node_id,status,outcome,generation,attempt,finished_at,expansion,spec_json,execution_json) VALUES ('a','run','job',?,?,0,0,?,'expected',?,?)`, source.status, source.outcome, source.finished, []byte(`{"id":"job","closures":{"generate":["group"]}}`), []byte(`{}`))
			server := New(engine.Store, nil)
			body := `{"source_generation":0,"body":{"jobs":[]},"registration":{"version":1}}`
			if !source.accepted {
				engineClaimHTTP(t, server.Handler(), raw, "POST", "/api/v1/runs/run/jobs/job/expansion", body, 409)
				return
			}
			for range 2 {
				engineClaimHTTP(t, server.Handler(), raw, "POST", "/api/v1/runs/run/jobs/job/expansion", body, 200)
			}
			node, err := tenant.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "job"})
			if err != nil || node.Expansion != runstate.ExpansionAccepted || node.Attempt != 0 || node.Generation != 0 {
				t.Fatalf("materialized expansion source changed: %+v %v", node, err)
			}
			var snapshot struct {
				Expansions []struct {
					SourceJob        string `json:"source_job"`
					SourceGeneration int64  `json:"source_generation"`
				} `json:"expansions"`
			}
			recorder := engineClaimHTTP(t, server.Handler(), raw, "GET", "/api/v1/runs/run/snapshot", "", 200)
			if err := json.Unmarshal(recorder.Body.Bytes(), &snapshot); err != nil || len(snapshot.Expansions) != 1 || snapshot.Expansions[0].SourceJob != "job" || snapshot.Expansions[0].SourceGeneration != 0 {
				t.Fatalf("owner snapshot omits the materialized expansion: %s %v", recorder.Body.String(), err)
			}
			engineClaimHTTP(t, server.Handler(), raw, "POST", "/api/v1/runs/run/jobs/job/expansion", `{"source_generation":1,"failure":{"code":"sdk_error","message":"wrong source"}}`, 409)
			engineClaimHTTP(t, server.Handler(), raw, "POST", "/api/v1/runs/run/jobs/job/expansion", `{"source_generation":-1,"failure":{"code":"sdk_error","message":"wrong source"}}`, 409)
		})
	}
}
