package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func acceptCapacityPlan(t *testing.T, server *serverFixture, tenant *store.Tenant, owner capability.Principal, scope, policy string, capacity, cost int, ids ...string) {
	t.Helper()
	plan := nodewire.PlanDoc{}
	for _, id := range ids {
		plan.Jobs = append(plan.Jobs, nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "body"}}, Concurrency: []nodewire.ConcurrencySpec{{Group: "serial", Scope: &scope, Capacity: &capacity, Cost: &cost, OnLimit: &policy}}})
	}
	acceptCapacityDocument(t, server, tenant, owner, plan)
}

func acceptCapacityDocument(t *testing.T, server *serverFixture, tenant *store.Tenant, owner capability.Principal, plan nodewire.PlanDoc) {
	t.Helper()
	acceptCapacityDocumentForRun(t, server, tenant, owner, "run", plan)
}

func acceptCapacityDocumentForRun(t *testing.T, server *serverFixture, tenant *store.Tenant, owner capability.Principal, runID string, plan nodewire.PlanDoc) {
	t.Helper()
	run, err := tenant.ReadRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	run.Request.Hash, err = runspec.CanonicalHash(run.Request)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := json.Marshal(run.Request)
	if err != nil {
		t.Fatal(err)
	}
	engineSQL(t, server.store, `UPDATE runs SET request_json=?,request_hash=? WHERE team='a' AND id=?`, sealed, run.Request.Hash, runID)
	declarations := runspec.CheckoutDeclarations{Version: 1}
	resolved, err := settings.ResolvePlan(settings.PlanInputs{Request: run.Request, Declarations: declarations, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	actor := engineActor(capability.Authorized{Principal: owner, Binding: owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: runID}})
	_, err = tenant.AcceptPlan(t.Context(), store.PlanAcceptance{RunID: runID, Actor: actor, Seal: runspec.SealInput{Request: run.Request, Declarations: declarations, Plan: body, Resolved: runspec.Resolved{Engine: engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}}, Args: map[string]string{}, SecretArgs: []string{}, Settings: resolved, Guards: runspec.Guards{Passed: true}}}})
	if err != nil {
		t.Fatal(err)
	}
}

func seedOtherCapacityHolder(t *testing.T, server *serverFixture, key string) {
	t.Helper()
	if err := teststore.SeedRun(server.store, t.Context(), "a", store.Run{RunSummary: runstate.RunSummary{ID: "other", Pipeline: "ci", Status: "running"}}); err != nil {
		t.Fatal(err)
	}
	engineSQL(t, server.store, `UPDATE runs SET dispatch='controller',plan_accepted_generation=1 WHERE team='a' AND id='other'`)
	engineSQL(t, server.store, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json) VALUES ('a','other','build','pending',?,?)`, []byte(`{"id":"build"}`), []byte(`{}`))
	engineSQL(t, server.store, `INSERT INTO concurrency_entries(team,key,capacity,updated_at) VALUES ('a',?,1,1)`, key)
	now := time.Now()
	engineSQL(t, server.store, `INSERT INTO concurrency_holders(team,key,holder_id,run_id,node_id,claimed_at,lease_expires_at) VALUES ('a',?,'other/-','other','',?,?)`, key, now.UnixNano(), now.Add(time.Hour).UnixNano())
}

func privateCapacityRequest(t *testing.T, server *serverFixture, bearer string, body any) int {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run/local-host/may-start", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, req)
	return w.Code
}

func TestPrivateStartRequiresAwardAndUsesAcceptedGroupSet(t *testing.T) {
	server, ownerClient, tenant, owner, ownerBearer := localHostAwardFixture(t)
	acceptCapacityDocument(t, server, tenant, owner, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{
		ID: "build", Steps: []nodewire.StepSpec{{ID: "body"}}, Concurrency: []nodewire.ConcurrencySpec{
			{Group: "global", Scope: new("global"), Capacity: new(3), Cost: new(2), OnLimit: new("queue")},
			{Group: "run", Scope: new("run"), Capacity: new(1), Cost: new(1), OnLimit: new("queue")},
			{Group: "machine", Scope: new("box"), Capacity: new(1), Cost: new(1), OnLimit: new("queue")},
		},
	}}})
	ownerActor := engineActor(capability.Authorized{Principal: owner, Binding: owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}})
	ref := runspec.NodeRef{RunID: "run", NodeID: "build"}
	if _, err := tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: ref, Actor: ownerActor}); err != nil {
		t.Fatal(err)
	}
	award, err := tenant.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Actor: ownerActor, Policy: runstate.SourceNone})
	if err != nil || award.Kind != runstate.Execute {
		t.Fatalf("award=%+v error=%v", award, err)
	}
	binding := runstate.CapacityBinding{RunID: "run", NodeID: "build", Generation: int64(award.Node.Generation)}
	if code := privateCapacityRequest(t, server, ownerBearer, localhostwire.LocalCapacityRequest{Binding: binding}); code != http.StatusForbidden && code != http.StatusConflict {
		t.Fatalf("owner obtained job permit: HTTP %d", code)
	}
	if err := ownerClient.AdoptClaim(t.Context(), award); err != nil {
		t.Fatal(err)
	}
	nodeClient, err := client.NewNodeHostClient(client.EngineOptions{URL: "http://local", HTTP: &http.Client{Transport: localHostRoundTripper{server.Handler()}}, Bearer: func(context.Context) (string, error) { return string(award.Bearer), nil }}, "run", "build")
	if err != nil {
		t.Fatal(err)
	}
	defer nodeClient.Close()
	actor := runstate.Actor{Kind: runstate.ActorHolder, NodeFence: runspec.NodeFence{RunID: "run", NodeID: "build", Holder: award.Node.ClaimedBy, Generation: award.Node.Generation}, CapabilityPrefix: award.Node.CapabilityPrefix}
	for _, host := range []*client.LocalHostClient{ownerClient, nodeClient} {
		response, err := host.MayStart(t.Context(), binding, actor)
		if err != nil || response.Kind != runstate.AcquireGranted {
			t.Fatalf("start=%+v error=%v", response, err)
		}
	}
	for key, cost := range map[string]int{"job:global:global": 2, "job:run:3:run:run": 1, "job:box:6:runner:machine": 1} {
		state, err := tenant.GetConcurrencyState(t.Context(), key)
		if err != nil || state.UsedCost != cost || len(state.Holders) != 1 {
			t.Fatalf("omitted sealed group %s: %+v error=%v", key, state, err)
		}
	}
	for _, change := range []string{"key", "capacity", "cost", "policy", "lease"} {
		body := map[string]any{"binding": binding, change: "caller-selected"}
		if code := privateCapacityRequest(t, server, string(award.Bearer), body); code != http.StatusBadRequest {
			t.Fatalf("caller selected %s: HTTP %d", change, code)
		}
	}
	for _, changed := range []runstate.CapacityBinding{{RunID: "run", NodeID: "wrong", Generation: binding.Generation}, {RunID: "run", NodeID: "build", Generation: binding.Generation + 1}, {RunID: "run", Generation: binding.Generation}} {
		code := privateCapacityRequest(t, server, string(award.Bearer), localhostwire.LocalCapacityRequest{Binding: changed})
		if code != http.StatusForbidden && code != http.StatusConflict && code != http.StatusNotFound {
			t.Fatalf("award widened to %+v: HTTP %d", changed, code)
		}
	}
}

func historyPermitFixture(t *testing.T) (*serverFixture, func(local bool, history time.Duration) *httptest.ResponseRecorder) {
	t.Helper()
	server, _, tenant, owner, _ := localHostAwardFixture(t)
	acceptCapacityDocument(t, server, tenant, owner, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "build", Steps: []nodewire.StepSpec{{ID: "body"}}}}})
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	teststore.SeedLocalAttemptHistory(t, server.store, "a", run.Request.Request.Pipeline, "build", 3)
	ref := runspec.NodeRef{RunID: "run", NodeID: "build"}
	actor := engineActor(capability.Authorized{Principal: owner, Binding: owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}})
	if _, err := tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: ref, Actor: actor}); err != nil {
		t.Fatal(err)
	}
	award, err := tenant.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Actor: actor, Policy: runstate.SourceNone})
	if err != nil || award.Kind != runstate.Execute {
		t.Fatalf("award = %+v, %v", award, err)
	}
	body, err := json.Marshal(localhostwire.LocalCapacityRequest{Binding: runstate.CapacityBinding{RunID: "run", NodeID: "build", Generation: int64(award.Node.Generation)}})
	if err != nil {
		t.Fatal(err)
	}
	return server, func(local bool, history time.Duration) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/runs/run/local-host/may-start", bytes.NewReader(body))
		if local {
			req = req.WithContext(localhostwire.WithLocalSocketPeer(req.Context(), localhostwire.LocalPeerIdentity{GOOS: "linux", UID: new(uint32(1000))}))
		}
		if history > 0 {
			req = req.WithContext(localhostwire.WithLocalBurstHistory(req.Context(), history))
		}
		req.Header.Set("Authorization", "Bearer "+string(award.Bearer))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		return w
	}
}

func TestPrivateStartReturnsLocalAttemptHistory(t *testing.T) {
	server, start := historyPermitFixture(t)
	for _, tc := range []struct {
		name    string
		local   bool
		history time.Duration
		failed  string
		want    int64
		samples int
	}{
		{"auto private socket", true, time.Minute, "", 5000, 3},
		{"history read out of time", true, time.Nanosecond, "", 0, 0},
		{"private socket without a burst lane", true, 0, "", 0, 0},
		{"HTTP runner", false, time.Minute, "", 0, 0},
		{"fewer samples than the default minimum", true, time.Minute, "history-%-0", 5000, 2},
		{"no successful samples", true, time.Minute, "history-%", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.failed != "" {
				engineSQL(t, server.store, "UPDATE node_attempts SET outcome='failed' WHERE run_id LIKE ?", tc.failed)
			}
			w := start(tc.local, tc.history)
			var result struct {
				Kind          runstate.AcquireKind
				ExpectedP99MS int64 `json:"expected_p99_ms"`
				SampleCount   int   `json:"sample_count"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || result.Kind != runstate.AcquireGranted {
				t.Fatalf("permit HTTP %d = %s, %v", w.Code, w.Body, err)
			}
			if result.ExpectedP99MS != tc.want || result.SampleCount != tc.samples {
				t.Fatalf("permit history = %d ms, %d samples; want %d ms, %d samples", result.ExpectedP99MS, result.SampleCount, tc.want, tc.samples)
			}
		})
	}
}

func TestAFailedHistoryReadLogsItsCauseAndStillPermitsTheStart(t *testing.T) {
	server, start := historyPermitFixture(t)
	var logs bytes.Buffer
	server.logger = slog.New(slog.NewTextHandler(&logs, nil))
	engineSQL(t, server.store, "ALTER TABLE node_attempts RENAME COLUMN executor_location TO executor_place")
	if w := start(true, time.Minute); w.Code != http.StatusOK || !strings.Contains(logs.String(), "read local attempt history") {
		t.Fatalf("permit with a broken history query = %d %s, log %q; want the permit and a logged cause", w.Code, w.Body, logs.String())
	}
}

func TestLocalAttemptHistoryRequiresDirectUnmeteredJobAward(t *testing.T) {
	ctx := localhostwire.WithLocalSocketPeer(t.Context(), localhostwire.LocalPeerIdentity{GOOS: "linux", UID: new(uint32(1000))})
	direct := capability.Capability{Unit: capability.UnitNode, Delivery: capability.DeliveryDirect}
	if usesLocalAttemptHistory(ctx, direct) {
		t.Error("history enabled without a burst lane")
	}
	ctx = localhostwire.WithLocalBurstHistory(ctx, time.Minute)
	for _, tc := range []struct {
		name  string
		award capability.Capability
		want  bool
	}{
		{"direct job", direct, true},
		{"metered root", capability.Capability{Unit: capability.UnitNode, Delivery: capability.DeliveryDirect, RootMetered: true}, false},
		{"metered award", capability.Capability{Unit: capability.UnitNode, Delivery: capability.DeliveryDirect, Billing: &capability.BillingProvenance{Metered: true}}, false},
		{"bootstrap", capability.Capability{Unit: capability.UnitNode, Delivery: capability.DeliveryBootstrap}, false},
		{"evaluation", capability.Capability{Unit: capability.UnitEval, Delivery: capability.DeliveryDirect}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := usesLocalAttemptHistory(ctx, tc.award); got != tc.want {
				t.Fatalf("history enabled = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLocalHostJobDurationsAnswersTheRunOwnerOnTheLocalSocket(t *testing.T) {
	server, host, tenant, owner, ownerBearer := localHostAwardFixture(t)
	acceptCapacityDocument(t, server, tenant, owner, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "build", Steps: []nodewire.StepSpec{{ID: "body"}}}}})
	run, err := tenant.ReadRun(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	teststore.SeedLocalAttemptHistory(t, server.store, "a", run.Request.Request.Pipeline, "build", 3)
	ref := runspec.NodeRef{RunID: "run", NodeID: "build"}
	actor := engineActor(capability.Authorized{Principal: owner, Binding: owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}})
	if _, err := tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: ref, Actor: actor}); err != nil {
		t.Fatal(err)
	}
	job, err := tenant.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Actor: actor, Policy: runstate.SourceNone})
	if err != nil || job.Kind != runstate.Execute {
		t.Fatalf("job award = %+v, %v", job, err)
	}
	if durations, err := host.JobDurations(t.Context(), "run"); err != nil || len(durations) != 0 {
		t.Fatalf("durations over HTTP = %v, %v; want none away from the local socket", durations, err)
	}
	for _, tc := range []struct {
		name   string
		bearer string
		status int
		want   map[string]int64
	}{
		{"run owner", ownerBearer, http.StatusOK, map[string]int64{"build": 5000}},
		{"job of the run", string(job.Bearer), http.StatusForbidden, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/run/local-host/job-durations", nil)
			req = req.WithContext(localhostwire.WithLocalSocketPeer(req.Context(), localhostwire.LocalPeerIdentity{GOOS: "linux", UID: new(uint32(1000))}))
			req.Header.Set("Authorization", "Bearer "+tc.bearer)
			w := httptest.NewRecorder()
			server.Handler().ServeHTTP(w, req)
			var result localhostwire.LocalJobDurations
			if w.Code == http.StatusOK {
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
					t.Fatal(err)
				}
			}
			if w.Code != tc.status || !maps.Equal(result.DurationsMS, tc.want) {
				t.Fatalf("HTTP %d with %v (%s), want %d with %v", w.Code, result.DurationsMS, w.Body, tc.status, tc.want)
			}
		})
	}
}
