package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

func seedLauncherWorkRun(t *testing.T, e *engineFixture, jobs ...string) {
	t.Helper()
	engineSQL(t, e.Store, `INSERT INTO credit_grants(reference,id,team,kind,amount_micro,created_at) VALUES ('compact-paid','compact-paid','a','paid',1000000000,1)`)
	engineSQL(t, e.Store, `UPDATE runs SET dispatch='controller'`)
	for _, job := range jobs {
		spec, err := json.Marshal(map[string]string{"id": job})
		if err != nil {
			t.Fatal(err)
		}
		engineSQL(t, e.Store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a','run',?,'pending',1,?,?)`, job, spec, []byte(`{}`))
	}
	engineAcceptedFixturePlan(t, e, "a", "run", jobs...)
}

func claimLauncherUnitForTest(t *testing.T, e *engineFixture, launcherPrefix string, target store.UnitRef) (store.UnitClaim, capability.LeaseRef) {
	t.Helper()
	claim, err := e.Store.AsOperator().ClaimUnit(t.Context(), store.UnitDemand{
		CapabilityPrefix: launcherPrefix,
		Target:           &target,
	})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := e.Store.AsOperator().ResolveAuthority(t.Context(), capability.AuthorityRef{
		Kind: capability.AuthorityCapability,
		ID:   claim.Award.CapabilityPrefix,
	})
	if err != nil {
		t.Fatal(err)
	}
	fence := capability.LeaseRef{
		Kind:       target.Kind,
		ID:         principal.Capability.UnitID,
		Holder:     claim.Award.Holder,
		Generation: int64(claim.Award.Generation),
	}
	return claim, fence
}

func postLauncherSyncWithHeaders(t *testing.T, h http.Handler, raw string, body controllerwire.LauncherSyncRequest, formatHeaders []string, wantStatus int) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/launcher/sync", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+raw)
	req.Header.Set("Content-Type", "application/json")
	for _, value := range formatHeaders {
		req.Header.Add(controllerwire.LauncherSyncResponseFormatHeader, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != wantStatus {
		t.Fatalf("POST /api/v1/launcher/sync status=%d want=%d body=%s", w.Code, wantStatus, w.Body.String())
	}
	return w
}

func TestEngineLauncherSyncCompactHeaderNegotiation(t *testing.T) {
	e, _ := engineRuntimeStore(t)
	seedLauncherWorkRun(t, e, "job")
	raw := engineHTTPRoot(t, e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
	claim, fence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job"})
	h := New(e.Store, slog.New(slog.NewTextHandler(io.Discard, nil))).WithEngineController(e.EngineController).Handler()

	reqBody := controllerwire.LauncherSyncRequest{
		Observed: []capability.LauncherObservation{{Award: fence}},
		Activations: []capability.LauncherActivation{{
			Award:         fence,
			NodeUID:       "node-uid-1",
			ReservationID: "res-1",
			Capacity:      &capability.CloudCapacityGrant{RequestedClass: "sparkwing-2cpu", GrantedClass: "sparkwing-2cpu"},
		}},
	}

	reqJSON, err := json.Marshal(reqBody)
	if err != nil {
		t.Fatal(err)
	}
	var reqKeys map[string]json.RawMessage
	if err := json.Unmarshal(reqJSON, &reqKeys); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"compact_activations", "format", "response_format", "activated_v1"} {
		if _, exists := reqKeys[forbidden]; exists {
			t.Fatalf("request JSON leaked %q: %s", forbidden, string(reqJSON))
		}
	}

	cases := []struct {
		name    string
		headers []string
		compact bool
	}{
		{name: "single_compact_v1", headers: []string{controllerwire.LauncherSyncActivationCompactV1}, compact: true},
		{name: "absent", headers: nil, compact: false},
		{name: "unknown", headers: []string{"activation-v2"}, compact: false},
		{name: "repeated", headers: []string{controllerwire.LauncherSyncActivationCompactV1, controllerwire.LauncherSyncActivationCompactV1}, compact: false},
		{name: "ambiguous", headers: []string{controllerwire.LauncherSyncActivationCompactV1, "other"}, compact: false},
		{name: "comma_joined", headers: []string{controllerwire.LauncherSyncActivationCompactV1 + ", " + controllerwire.LauncherSyncActivationCompactV1}, compact: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := postLauncherSyncWithHeaders(t, h, raw, reqBody, tc.headers, http.StatusOK)
			rawBody := w.Body.String()
			if len(claim.Bearer) > 0 && strings.Contains(rawBody, string(claim.Bearer)) {
				t.Fatalf("response leaked bearer: %s", rawBody)
			}
			var decoded controllerwire.LauncherSyncResponse
			if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			var rawFields map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &rawFields); err != nil {
				t.Fatal(err)
			}
			if _, ok := rawFields["awards"]; !ok {
				t.Fatalf("missing required awards array: %s", rawBody)
			}
			if _, ok := rawFields["retired"]; !ok {
				t.Fatalf("missing required retired array: %s", rawBody)
			}
			if tc.compact {
				if len(decoded.ActivatedV1) != 1 || len(decoded.Awards) != 0 || len(decoded.Retired) != 0 {
					t.Fatalf("compact response=%+v raw=%s", decoded, rawBody)
				}
				if string(rawFields["awards"]) != "[]" || string(rawFields["retired"]) != "[]" {
					t.Fatalf("empty awards/retired shapes changed: %s", rawBody)
				}
				item := decoded.ActivatedV1[0]
				if item.Award != fence || item.Team != "a" || item.RunID != "run" || item.JobID != "job" || item.Attempt != 0 || item.LeaseExpiresAt.IsZero() || !controllerwire.ValidCompactResources(item.CloudResources) {
					t.Fatalf("unexpected compact item: %+v", item)
				}
				if !strings.Contains(rawBody, `"attempt":0`) {
					t.Fatalf("compact response omitted explicit attempt zero: %s", rawBody)
				}
				for _, disallowed := range []string{`"capability"`, `"engine"`, `"source"`, `"plan"`, `"spec"`, `"accepted"`, `"cloud_upsize_enabled"`} {
					if strings.Contains(rawBody, disallowed) {
						t.Fatalf("compact response contained disallowed field %s: %s", disallowed, rawBody)
					}
				}
			} else {
				if _, hasCompact := rawFields["activated_v1"]; hasCompact {
					t.Fatalf("legacy response unexpectedly included activated_v1: %s", rawBody)
				}
				if len(decoded.ActivatedV1) != 0 || len(decoded.Awards) != 1 || len(decoded.Retired) != 0 {
					t.Fatalf("legacy response=%+v raw=%s", decoded, rawBody)
				}
			}
		})
	}
}

func TestEngineLauncherSyncCompactMixedBatchAndEligibility(t *testing.T) {
	e, _ := engineRuntimeStore(t)
	seedLauncherWorkRun(t, e, "job-active", "job-sibling", "job-eval-src")
	engineSQL(t, e.Store, `UPDATE triggers SET unit_kind='plan'`)
	engineSQL(t, e.Store, `UPDATE nodes SET status='done',outcome='success',finished_at=1,generation=7,expansion='expected' WHERE run_id='run' AND node_id='job-eval-src'`)
	engineSQL(t, e.Store, `INSERT INTO eval_units(team,run_id,source_node_id,source_generation,status) VALUES ('a','run','job-eval-src',7,'pending')`)
	engineSQL(t, e.Store, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,lineage_json,log_retention_class,log_retention_days) SELECT team,'corrupt',2,pipeline,status,CAST(REPLACE(CAST(request_json AS TEXT),'"run"','"corrupt"') AS BLOB),request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,lineage_json,log_retention_class,log_retention_days FROM runs WHERE id='run'`)
	engineSQL(t, e.Store, `INSERT INTO triggers(team,id,unit_kind,available_at,created_at,expires_at,needs_labels,prefers_labels) SELECT team,'corrupt',unit_kind,available_at,created_at,expires_at,needs_labels,prefers_labels FROM triggers WHERE id='run'`)
	engineSQL(t, e.Store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a','corrupt','job-corrupt','pending',1,?,?)`, []byte(`{"id":"job-corrupt"}`), []byte(`{}`))
	engineAcceptedFixturePlan(t, e, "a", "corrupt", "job-corrupt")

	raw := engineHTTPRoot(t, e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
	_, activeFence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job-active"})
	_, siblingFence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job-sibling"})
	_, planFence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitPlan, RunID: "run"})
	_, evalFence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitEval, RunID: "run", NodeID: "job-eval-src", SourceGeneration: 7})
	_, corruptFence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitNode, RunID: "corrupt", NodeID: "job-corrupt"})
	staleFence := activeFence
	staleFence.Generation++

	if _, err := teststore.SQL(t, e.Store).ExecContext(t.Context(), `UPDATE runs SET request_json=? WHERE id='corrupt'`, []byte(`{`)); err != nil {
		t.Fatal(err)
	}

	h := New(e.Store, slog.New(slog.NewTextHandler(io.Discard, nil))).WithEngineController(e.EngineController).Handler()
	req := controllerwire.LauncherSyncRequest{
		Observed: []capability.LauncherObservation{
			{Award: activeFence},
			{Award: siblingFence},
			{Award: planFence},
			{Award: evalFence},
			{Award: staleFence},
			{Award: corruptFence},
		},
		Activations: []capability.LauncherActivation{
			{Award: activeFence, NodeUID: "node-active", ReservationID: "res-active", Capacity: &capability.CloudCapacityGrant{RequestedClass: "sparkwing-2cpu", GrantedClass: "sparkwing-2cpu"}},
			{Award: planFence, NodeUID: "node-plan", ReservationID: "res-plan", Capacity: &capability.CloudCapacityGrant{RequestedClass: "sparkwing-2cpu", GrantedClass: "sparkwing-2cpu"}},
			{Award: evalFence, NodeUID: "node-eval", ReservationID: "res-eval", Capacity: &capability.CloudCapacityGrant{RequestedClass: "sparkwing-2cpu", GrantedClass: "sparkwing-2cpu"}},
			{Award: staleFence, NodeUID: "node-stale", ReservationID: "res-stale", Capacity: &capability.CloudCapacityGrant{RequestedClass: "sparkwing-2cpu", GrantedClass: "sparkwing-2cpu"}},
			{Award: corruptFence, NodeUID: "node-corrupt", ReservationID: "res-corrupt", Capacity: &capability.CloudCapacityGrant{RequestedClass: "sparkwing-2cpu", GrantedClass: "sparkwing-2cpu"}},
		},
		Preparing: []capability.LeaseRef{activeFence, siblingFence},
	}

	w := postLauncherSyncWithHeaders(t, h, raw, req, []string{controllerwire.LauncherSyncActivationCompactV1}, http.StatusOK)
	var resp controllerwire.LauncherSyncResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.ActivatedV1) != 1 || resp.ActivatedV1[0].Award != activeFence || resp.ActivatedV1[0].JobID != "job-active" {
		t.Fatalf("activated_v1=%+v want only active Cloud work node", resp.ActivatedV1)
	}
	if len(resp.Awards) != 3 {
		t.Fatalf("awards=%+v want sibling work + plan + eval", resp.Awards)
	}
	seenLegacy := map[capability.UnitKind]int{}
	for _, award := range resp.Awards {
		if award.Unit == capability.UnitNode && award.UnitID == activeFence.ID {
			t.Fatalf("activated Cloud work node duplicated into legacy awards: %+v", resp)
		}
		seenLegacy[award.Unit]++
	}
	if seenLegacy[capability.UnitNode] != 1 || seenLegacy[capability.UnitPlan] != 1 || seenLegacy[capability.UnitEval] != 1 {
		t.Fatalf("legacy award kinds=%v want 1 node, 1 plan, 1 eval", seenLegacy)
	}
	if len(resp.Retired) != 1 || resp.Retired[0] != staleFence {
		t.Fatalf("retired=%+v want [%+v]", resp.Retired, staleFence)
	}
	if len(resp.Deferred) != 1 || resp.Deferred[0] != corruptFence {
		t.Fatalf("deferred=%+v want [%+v]", resp.Deferred, corruptFence)
	}
	if len(resp.Prepared) != 2 {
		t.Fatalf("prepared=%+v want 2 preparation receipts", resp.Prepared)
	}
}

func TestStoreLauncherSyncCompactEligibilityGuards(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	fence := capability.LeaseRef{Kind: capability.UnitNode, ID: "unit-1", Holder: "launcher", Generation: 2}
	activation := capability.LauncherActivation{Award: fence, NodeUID: "node-1", ReservationID: "res-1"}

	baseAward := func() store.LauncherAward {
		identity := engineid.Identity{Version: "v1.2.3", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.2.3"}, ManifestDigest: strings.Repeat("a", 64)}
		req := runspec.SealedRequest{
			RunID: "run-1",
			Request: runspec.Request{
				Team: "team-a",
				Git:  runspec.Git{Repository: runspec.Repository{Key: "git:github.com/team/repo"}, SHA: strings.Repeat("a", 40)},
			},
		}
		req.Request.Source.Location = runspec.SourceLocation{RemoteURL: "https://github.com/team/repo", PipelineDir: ".sparkwing"}
		spec := runspec.Spec{Request: req, Resolved: runspec.Resolved{Engine: identity}}
		return store.LauncherAward{
			Fence: fence,
			Capability: capability.Capability{
				Prefix:        "cap-1",
				Unit:          capability.UnitNode,
				UnitID:        "unit-1",
				Purpose:       capability.PurposeWork,
				Delivery:      capability.DeliveryBootstrap,
				ExecutionHost: "node:node-1",
				Billing:       &capability.BillingProvenance{ExecutorClass: store.TierCloud},
				Binding: capability.Binding{
					Kind:       capability.BindingNode,
					RunID:      "run-1",
					NodeID:     "job-1",
					Holder:     "launcher",
					Generation: 2,
					Attempt:    1,
				},
			},
			Claim: store.UnitClaim{
				Kind:   capability.UnitNode,
				RunID:  "run-1",
				NodeID: "job-1",
				Award: runstate.ClaimAward{
					Holder:         "launcher",
					Generation:     2,
					LeaseExpiresAt: now.Add(time.Hour),
				},
			},
			Node: runstate.NodeRow{
				Ref:       runspec.NodeRef{RunID: "run-1", NodeID: "job-1"},
				Execution: runspec.JobExecutionSettings{},
			},
			Run: store.RunRow{
				Team: "team-a",
				Execution: runstate.Execution{
					ID:       "run-1",
					Request:  req,
					Spec:     &spec,
					Plan:     json.RawMessage(`{"jobs":[{"id":"job-1"}]}`),
					PlanHash: "plan-hash",
				},
			},
			CloudResources: &match.Resources{Cores: 2, MemoryBytes: 4 << 30},
		}
	}

	cases := []struct {
		name     string
		mutate   func(*store.LauncherAward)
		wantKind string
	}{
		{name: "eligible_cloud_work", mutate: func(*store.LauncherAward) {}, wantKind: "compact"},
		{name: "wrong_execution_host", mutate: func(a *store.LauncherAward) { a.Capability.ExecutionHost = "node:other" }, wantKind: "legacy"},
		{name: "unsealed_execution_host", mutate: func(a *store.LauncherAward) { a.Capability.ExecutionHost = "" }, wantKind: "legacy"},
		{name: "non_cloud_executor_class", mutate: func(a *store.LauncherAward) {
			a.Capability.Billing = &capability.BillingProvenance{ExecutorClass: "runner"}
		}, wantKind: "legacy"},
		{name: "nil_billing", mutate: func(a *store.LauncherAward) { a.Capability.Billing = nil }, wantKind: "legacy"},
		{name: "nil_cloud_resources", mutate: func(a *store.LauncherAward) { a.CloudResources = nil }, wantKind: "legacy"},
		{name: "zero_cores", mutate: func(a *store.LauncherAward) { a.CloudResources = &match.Resources{Cores: 0, MemoryBytes: 4 << 30} }, wantKind: "legacy"},
		{name: "nan_cores", mutate: func(a *store.LauncherAward) {
			a.CloudResources = &match.Resources{Cores: math.NaN(), MemoryBytes: 4 << 30}
		}, wantKind: "legacy"},
		{name: "zero_memory", mutate: func(a *store.LauncherAward) { a.CloudResources = &match.Resources{Cores: 2, MemoryBytes: 0} }, wantKind: "legacy"},
		{name: "invalid_full_award_still_defers", mutate: func(a *store.LauncherAward) { a.Capability.Binding.NodeID = "wrong-job" }, wantKind: "deferred"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			award := baseAward()
			tc.mutate(&award)
			reader := storeLauncherSync{store: launcherAwardSnapshot{award}}
			resp, err := reader.ReadLauncherSync(t.Context(), capability.AuthorityRef{}, controllerwire.LauncherSyncRequest{
				Observed:           []capability.LauncherObservation{{Award: fence}},
				Activations:        []capability.LauncherActivation{activation},
				CompactActivations: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			switch tc.wantKind {
			case "compact":
				if len(resp.ActivatedV1) != 1 || len(resp.Awards) != 0 || len(resp.Deferred) != 0 || len(resp.Retired) != 0 {
					t.Fatalf("got=%+v want compact", resp)
				}
			case "legacy":
				if len(resp.ActivatedV1) != 0 || len(resp.Awards) != 1 || len(resp.Deferred) != 0 || len(resp.Retired) != 0 {
					t.Fatalf("got=%+v want legacy", resp)
				}
			case "deferred":
				if len(resp.ActivatedV1) != 0 || len(resp.Awards) != 0 || len(resp.Deferred) != 1 || len(resp.Retired) != 0 {
					t.Fatalf("got=%+v want deferred", resp)
				}
			}
		})
	}
}

func TestEngineLauncherSyncCompactReplicaHandoffAndExchange(t *testing.T) {
	e1, _ := engineRuntimeStore(t)
	seedLauncherWorkRun(t, e1, "job")
	raw := engineHTTPRoot(t, e1, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
	e1.claimProfiles = engineProfileFake{}
	e1.RunnerPolicy = runnerAdmissionFunc(func(context.Context, string) error { return nil })

	e2 := NewEngineController(e1.Store, EngineController{
		RunnerPolicy: runnerAdmissionFunc(func(context.Context, string) error { return nil }),
	})
	h1 := New(e1.Store, slog.New(slog.NewTextHandler(io.Discard, nil))).WithEngineController(e1.EngineController).Handler()
	h2 := New(e1.Store, slog.New(slog.NewTextHandler(io.Discard, nil))).WithEngineController(e2).Handler()

	claimW := engineClaimHTTP(t, h1, raw, http.MethodPost, "/api/v1/launcher/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
	var claimResp controllerwire.ClaimResponse
	if err := json.Unmarshal(claimW.Body.Bytes(), &claimResp); err != nil || claimResp.Claim == nil {
		t.Fatalf("replica 1 claim: %s %v", claimW.Body.String(), err)
	}
	fence := capability.LeaseRef{
		Kind:       capability.UnitNode,
		ID:         claimResp.Claim.UnitID,
		Holder:     claimResp.Claim.Binding.Holder,
		Generation: claimResp.Claim.Binding.Generation,
	}

	prepW := postLauncherSyncWithHeaders(t, h1, raw, controllerwire.LauncherSyncRequest{
		Observed:  []capability.LauncherObservation{{Award: fence, Reservation: true}},
		Preparing: []capability.LeaseRef{fence},
	}, nil, http.StatusOK)
	var prepResp controllerwire.LauncherSyncResponse
	if err := json.Unmarshal(prepW.Body.Bytes(), &prepResp); err != nil || len(prepResp.Prepared) != 1 || len(prepResp.Awards) != 1 {
		t.Fatalf("replica 1 preparation sync: %s %v", prepW.Body.String(), err)
	}

	actW := postLauncherSyncWithHeaders(t, h2, raw, controllerwire.LauncherSyncRequest{
		Observed: []capability.LauncherObservation{{Award: fence}},
		Activations: []capability.LauncherActivation{{
			Award:         fence,
			NodeUID:       "replica-node-uid",
			ReservationID: "replica-res",
			Capacity:      &capability.CloudCapacityGrant{RequestedClass: "sparkwing-2cpu", GrantedClass: "sparkwing-2cpu"},
		}},
	}, []string{controllerwire.LauncherSyncActivationCompactV1}, http.StatusOK)
	var actResp controllerwire.LauncherSyncResponse
	if err := json.Unmarshal(actW.Body.Bytes(), &actResp); err != nil || len(actResp.ActivatedV1) != 1 || len(actResp.Awards) != 0 {
		t.Fatalf("replica 2 compact activation sync: %s %v", actW.Body.String(), err)
	}

	exchW := engineClaimHTTP(t, h2, claimResp.Claim.Capability, http.MethodPost, "/api/v1/claims/exchange", `{}`, http.StatusOK)
	var exchanged controllerwire.ExchangeResponse
	if err := json.Unmarshal(exchW.Body.Bytes(), &exchanged); err != nil || exchanged.Claim.Delivery != capability.DeliveryDirect || exchanged.Claim.UnitID != fence.ID {
		t.Fatalf("replica 2 exchange: %s %v", exchW.Body.String(), err)
	}
	engineClaimHTTP(t, h2, claimResp.Claim.Capability, http.MethodPost, "/api/v1/claims/exchange", `{}`, http.StatusUnauthorized)
}

func TestEngineLauncherSyncCompactCapacityExhaustedAndRejectedRetire(t *testing.T) {
	e, _ := engineRuntimeStore(t)
	seedLauncherWorkRun(t, e, "job-rejected", "job-unconfigured")
	raw := engineHTTPRoot(t, e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
	_, rejectedFence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job-rejected"})
	_, capFence := claimLauncherUnitForTest(t, e, "launcher", store.UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job-unconfigured"})
	h := New(e.Store, slog.New(slog.NewTextHandler(io.Discard, nil))).WithEngineController(e.EngineController).Handler()

	w := postLauncherSyncWithHeaders(t, h, raw, controllerwire.LauncherSyncRequest{
		Observed: []capability.LauncherObservation{{Award: rejectedFence, Rejected: true}},
		Capacity: []controllerwire.LauncherCapacityObservation{{Award: capFence, Unconfigured: true}},
	}, []string{controllerwire.LauncherSyncActivationCompactV1}, http.StatusOK)
	var resp controllerwire.LauncherSyncResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.ActivatedV1) != 0 || len(resp.Awards) != 0 || len(resp.Retired) != 2 {
		t.Fatalf("rejected/unconfigured response=%+v want 2 retired and 0 compact", resp)
	}
}
