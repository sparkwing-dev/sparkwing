package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/lease"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/runners"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type nodeOmissionFixture struct {
	server       *Server
	serverOff    *Server
	store        *store.Store
	engine       *engineFixture
	tenant       *store.Tenant
	owner        capability.Principal
	ownerBearer  string
	launcherRaw  string
	bootstrapRaw string
	nodePrefix   string
	nodeBearer   string
	nodeClaim    controllerwire.ClaimedUnit
	identity     string
	acceptedGen  int64
	clockMu      sync.Mutex
	clockNow     time.Time
}

func (f *nodeOmissionFixture) now() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.clockNow
}

func (f *nodeOmissionFixture) advance(d time.Duration) {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	f.clockNow = f.clockNow.Add(d)
}

func newNodeOmissionFixtureOn(t *testing.T, open storeOpener) *nodeOmissionFixture {
	t.Helper()
	f := &nodeOmissionFixture{
		clockNow: time.Now().UTC().Truncate(time.Second),
	}
	e, tenant := engineRuntimeStoreOn(t, open, teststore.WithClock(f.now))
	engineSQL(t, e.Store, `UPDATE triggers SET expires_at=? WHERE team='a' AND id='run'`, f.now().Add(time.Hour).UnixNano())
	if _, err := tenant.RecordCreditGrant(t.Context(), store.CreditGrantRequest{
		Kind:        store.CreditGrantFree,
		AmountMicro: 100_000_000,
		Reference:   "node-omission-fixture",
		CreatedBy:   "fixture",
	}); err != nil {
		t.Fatal(err)
	}
	engineRuntimeClaim(t, e, capability.UnitNode)
	engineSQL(t, e.Store, `DELETE FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`)
	e.claimProfiles = engineProfileFake{}
	e.RunnerPolicy = runnerAdmissionFunc(func(context.Context, string) error { return nil })

	ownerAward, err := e.Store.AsOperator().ClaimUnit(t.Context(), store.UnitDemand{
		CapabilityPrefix: "runner",
		Target:           &store.UnitRef{Kind: capability.UnitTrigger, RunID: "run"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerPrincipal, err := e.Store.AsOperator().LookupCapability(t.Context(), sha256.Sum256(ownerAward.Bearer))
	if err != nil {
		t.Fatal(err)
	}

	commit := "0123456789abcdef0123456789abcdef01234567"
	sealedReq, err := runspec.SealRequest(runspec.Request{
		Version:  1,
		Team:     "a",
		Pipeline: "ci",
		Mode:     runspec.IntakeExecute,
		Dispatch: runspec.DispatchController,
		Origin:   runspec.OriginTrigger,
		Git: runspec.Git{
			Repository: runspec.Repository{Key: "gh:1"},
			SHA:        commit,
		},
		Source: runspec.Source{
			Ref:      commit,
			Location: runspec.SourceLocation{RemoteURL: "https://example.com/acme/repo.git", PipelineDir: ".sparkwing"},
		},
		RequestedArgs: map[string]string{},
		SecretArgs:    runspec.Optional[[]string]{Set: true, Value: []string{}},
	}, runspec.IntakeFacts{
		RunID:      "run",
		AdmittedAt: f.now(),
		Provenance: assertedProvenance(t, "ci", "", commit),
	})
	if err != nil {
		t.Fatal(err)
	}
	reqBytes, err := json.Marshal(sealedReq)
	if err != nil {
		t.Fatal(err)
	}
	engineSQL(t, e.Store, `UPDATE runs SET request_json=?,request_hash=? WHERE team='a' AND id='run'`, reqBytes, string(sealedReq.Hash))

	plan := nodewire.PlanDoc{
		Jobs: []nodewire.JobSpec{
			{ID: "job-a", Steps: []nodewire.StepSpec{{ID: "step-a"}}},
			{ID: "job-b", Steps: []nodewire.StepSpec{{ID: "step-b"}}},
		},
	}
	planBytes, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	declarations := runspec.CheckoutDeclarations{Version: 1}
	resolvedSettings, err := settings.ResolvePlan(settings.PlanInputs{
		Request:      sealedReq,
		Declarations: declarations,
		Plan:         plan,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerActor := engineActor(capability.Authorized{
		Principal: ownerPrincipal,
		Binding:   ownerPrincipal.Capability.Binding,
		Target:    capability.Target{Team: "a", RunID: "run"},
	})
	if _, err := tenant.AcceptPlan(t.Context(), store.PlanAcceptance{
		RunID: "run",
		Actor: ownerActor,
		Seal: runspec.SealInput{
			Request:      sealedReq,
			Declarations: declarations,
			Plan:         planBytes,
			Now:          f.now(),
			Resolved: runspec.Resolved{
				Engine: engineid.Identity{
					Version:        "v1.0.0",
					ManifestDigest: "manifest",
					Pin:            engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"},
				},
				Args:                map[string]string{},
				SecretArgs:          []string{},
				SecretNames:         []string{"API_KEY"},
				OptionalSecretNames: []string{"API_KEY"},
				Settings:            resolvedSettings,
				Guards:              runspec.Guards{Passed: true},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, jobID := range []string{"job-a", "job-b"} {
		if _, err := tenant.TransitionNode(t.Context(), store.ReadyNode{
			Ref:   runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(jobID)},
			Actor: ownerActor,
		}); err != nil {
			t.Fatal(err)
		}
	}
	engineSQL(t, e.Store, `UPDATE runs SET dispatch='controller' WHERE team='a' AND id='run'`)

	launcherRaw := engineHTTPRoot(t, e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(e.Store, logger).WithEngineController(e.EngineController)
	srvOff := New(e.Store, logger).WithEngineController(e.EngineController).WithNodeSnapshotOmission(false)

	claimRec := engineClaimHTTP(t, srv.Handler(), launcherRaw, "POST", "/api/v1/launcher/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
	if claimRec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" || claimRec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
		t.Fatalf("launcher claim unexpectedly carried omission headers: %+v", claimRec.Header())
	}
	if strings.Contains(claimRec.Body.String(), "accepted_generation") {
		t.Fatalf("launcher claim body unexpectedly changed shape: %s", claimRec.Body.String())
	}
	var claimResp controllerwire.ClaimResponse
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil || claimResp.Claim == nil {
		t.Fatalf("launcher claim decode: %s (%v)", claimRec.Body.String(), err)
	}
	if claimResp.Claim.JobID != "job-a" {
		t.Fatalf("expected launcher to claim job-a first, got %q", claimResp.Claim.JobID)
	}
	syncBody, err := json.Marshal(controllerwire.LauncherSyncRequest{
		Observed: []capability.LauncherObservation{{
			Award: capability.LeaseRef{
				Kind:       capability.UnitNode,
				ID:         claimResp.Claim.UnitID,
				Holder:     claimResp.Claim.Binding.Holder,
				Generation: claimResp.Claim.Binding.Generation,
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	syncRec := engineClaimHTTP(t, srv.Handler(), launcherRaw, "POST", "/api/v1/launcher/sync", string(syncBody), http.StatusOK)
	if syncRec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" || syncRec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
		t.Fatalf("launcher sync unexpectedly carried omission headers: %+v", syncRec.Header())
	}

	exchRec := engineClaimHTTP(t, srv.Handler(), claimResp.Claim.Capability, "POST", "/api/v1/claims/exchange", `{}`, http.StatusOK)
	genHeader := exchRec.Header().Get(localhostwire.AcceptedGenerationHeader)
	gen, err := strconv.ParseInt(genHeader, 10, 64)
	if err != nil || gen <= 0 {
		t.Fatalf("exchange missing positive %s header: %q", localhostwire.AcceptedGenerationHeader, genHeader)
	}
	if strings.Contains(exchRec.Body.String(), "accepted_generation") {
		t.Fatalf("exchange JSON body unexpectedly included accepted_generation: %s", exchRec.Body.String())
	}
	var exchResp controllerwire.ExchangeResponse
	if err := json.Unmarshal(exchRec.Body.Bytes(), &exchResp); err != nil {
		t.Fatalf("exchange decode: %v", err)
	}
	if exchResp.Claim.Accepted == nil {
		t.Fatal("exchange response missing accepted documents")
	}
	exchResp.Claim.Accepted.AcceptedGeneration = gen
	id := localhostwire.AcceptedIdentity{
		RunID:       "run",
		RequestHash: string(exchResp.Claim.Request.Hash),
		SpecHash:    string(exchResp.Claim.Accepted.Spec.Hash),
		PlanHash:    string(exchResp.Claim.Accepted.PlanHash),
		Generation:  gen,
	}
	if !id.Valid() {
		t.Fatalf("invalid accepted identity from exchange: %+v", id)
	}

	nodePrincipal, err := e.Store.AsOperator().LookupCapability(t.Context(), sha256.Sum256([]byte(exchResp.Claim.Capability)))
	if err != nil {
		t.Fatal(err)
	}

	f.server = srv
	f.serverOff = srvOff
	f.store = e.Store
	f.engine = e
	f.tenant = tenant
	f.owner = ownerPrincipal
	f.ownerBearer = string(ownerAward.Bearer)
	f.launcherRaw = launcherRaw
	f.bootstrapRaw = claimResp.Claim.Capability
	f.nodePrefix = nodePrincipal.Capability.Prefix
	f.nodeBearer = exchResp.Claim.Capability
	f.nodeClaim = exchResp.Claim
	f.identity = id.Format()
	f.acceptedGen = gen
	return f
}

func doNodeSnapshotHTTP(t *testing.T, h http.Handler, bearer, runID, jobID string, heldHeaders ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/local-host/nodes/"+jobID+"/snapshot", nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for _, v := range heldHeaders {
		req.Header.Add(localhostwire.AcceptedHeldHeader, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeNodeSnapshot(t *testing.T, rec *httptest.ResponseRecorder) localhostwire.LocalNodeSnapshot {
	t.Helper()
	var out localhostwire.LocalNodeSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode node snapshot (status %d): %v\nbody: %s", rec.Code, err, rec.Body.String())
	}
	return out
}

type nodeHostFunc func(context.Context, nodehost.NodeInput) error

func (f nodeHostFunc) Execute(ctx context.Context, input nodehost.NodeInput) error {
	return f(ctx, input)
}

func TestNodeSnapshotOmissionSQLite(t *testing.T) {
	testNodeSnapshotOmissionOn(t, openEngineSQLite)
}

func TestNodeSnapshotOmissionPostgres(t *testing.T) {
	testNodeSnapshotOmissionOn(t, OpenPostgresTestStore)
}

func testNodeSnapshotOmissionOn(t *testing.T, open storeOpener) {
	t.Run("omission match, mismatch, switch off, mixed versions, and derived SDK inputs parity", func(t *testing.T) {
		f := newNodeOmissionFixtureOn(t, open)

		omittedRec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		if omittedRec.Code != http.StatusOK {
			t.Fatalf("omitted read status %d: %s", omittedRec.Code, omittedRec.Body.String())
		}
		if got := omittedRec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		if got := omittedRec.Header().Get(localhostwire.AcceptedOmittedHeader); got != f.identity {
			t.Fatalf("%s = %q, want %q", localhostwire.AcceptedOmittedHeader, got, f.identity)
		}
		omittedSnap := decodeNodeSnapshot(t, omittedRec)
		if omittedSnap.Run.Spec != nil || (len(omittedSnap.Run.Plan) != 0 && string(omittedSnap.Run.Plan) != "null") {
			t.Fatalf("expected nil Spec and Plan on omission, got spec=%v plan=%s", omittedSnap.Run.Spec != nil, string(omittedSnap.Run.Plan))
		}

		fullRec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a")
		if fullRec.Code != http.StatusOK {
			t.Fatalf("full read status %d: %s", fullRec.Code, fullRec.Body.String())
		}
		if got := fullRec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", got)
		}
		if got := fullRec.Header().Get(localhostwire.AcceptedOmittedHeader); got != "" {
			t.Fatalf("unexpected %s on unhinted read: %q", localhostwire.AcceptedOmittedHeader, got)
		}
		if got := fullRec.Header().Get(localhostwire.AcceptedGenerationHeader); got != "" {
			t.Fatalf("unhinted snapshot read unexpectedly emitted %s = %q", localhostwire.AcceptedGenerationHeader, got)
		}
		fullSnap := decodeNodeSnapshot(t, fullRec)
		if fullSnap.Run.Spec == nil || len(fullSnap.Run.Plan) == 0 {
			t.Fatal("expected full Spec and Plan without held header")
		}

		badHints := [][]string{
			{"v1;other-run;" + string(f.nodeClaim.Request.Hash) + ";" + string(f.nodeClaim.Accepted.Spec.Hash) + ";" + string(f.nodeClaim.Accepted.PlanHash) + ";" + strconv.FormatInt(f.acceptedGen, 10)},
			{"v1;run;wrong;" + string(f.nodeClaim.Accepted.Spec.Hash) + ";" + string(f.nodeClaim.Accepted.PlanHash) + ";" + strconv.FormatInt(f.acceptedGen, 10)},
			{"v1;run;" + string(f.nodeClaim.Request.Hash) + ";wrong;" + string(f.nodeClaim.Accepted.PlanHash) + ";" + strconv.FormatInt(f.acceptedGen, 10)},
			{"v1;run;" + string(f.nodeClaim.Request.Hash) + ";" + string(f.nodeClaim.Accepted.Spec.Hash) + ";wrong;" + strconv.FormatInt(f.acceptedGen, 10)},
			{"v1;run;" + string(f.nodeClaim.Request.Hash) + ";" + string(f.nodeClaim.Accepted.Spec.Hash) + ";" + string(f.nodeClaim.Accepted.PlanHash) + ";" + strconv.FormatInt(f.acceptedGen+1, 10)},
			{"garbage-header"},
			{f.identity, f.identity},
		}
		for _, headers := range badHints {
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", headers...)
			if rec.Code != http.StatusOK {
				t.Fatalf("bad hint %q status %d: %s", headers, rec.Code, rec.Body.String())
			}
			if rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
				t.Fatalf("bad hint %q unexpectedly omitted", headers)
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatalf("bad hint %q did not return full Spec and Plan", headers)
			}
		}

		offRec := doNodeSnapshotHTTP(t, f.serverOff.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		if offRec.Code != http.StatusOK {
			t.Fatalf("switch-off read status %d: %s", offRec.Code, offRec.Body.String())
		}
		if offRec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || offRec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
			t.Fatalf("switch-off emitted omission headers: %+v", offRec.Header())
		}
		offSnap := decodeNodeSnapshot(t, offRec)
		if offSnap.Run.Spec == nil || len(offSnap.Run.Plan) == 0 {
			t.Fatal("switch-off did not return full Spec and Plan")
		}

		useOff := false
		var seenOmitted []string
		mixedClient, err := client.NewNodeHostClient(client.EngineOptions{
			URL: "http://local",
			HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				h := f.server.Handler()
				if useOff {
					h = f.serverOff.Handler()
				}
				resp, err := (localHostRoundTripper{h}).RoundTrip(r)
				if err == nil && strings.HasSuffix(r.URL.Path, "/snapshot") {
					seenOmitted = append(seenOmitted, resp.Header.Get(localhostwire.AcceptedOmittedHeader))
				}
				return resp, err
			})},
			Bearer: func(context.Context) (string, error) { return f.nodeBearer, nil },
		}, "run", "job-a")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = mixedClient.Close() })
		mixedClient.SeedAccepted(f.nodeClaim.RunID, f.nodeClaim.Request, f.nodeClaim.Accepted.Spec, f.nodeClaim.Accepted.Plan, f.nodeClaim.Accepted.PlanHash, f.acceptedGen)

		snapOn, err := mixedClient.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatalf("mixedClient ON read: %v", err)
		}
		useOff = true
		snapOff, err := mixedClient.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatalf("mixedClient OFF fallback read: %v", err)
		}
		if !reflect.DeepEqual(snapOn, snapOff) {
			t.Fatal("omitted read and switch-off full read produced different RunSnapshot")
		}
		if !reflect.DeepEqual(seenOmitted, []string{f.identity, ""}) {
			t.Fatalf("mixed transition omitted headers = %q, want [%q, \"\"]", seenOmitted, f.identity)
		}

		clientOn, err := client.NewNodeHostClient(client.EngineOptions{
			URL:    "http://local",
			HTTP:   &http.Client{Transport: localHostRoundTripper{f.server.Handler()}},
			Bearer: func(context.Context) (string, error) { return f.nodeBearer, nil },
		}, "run", "job-a")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = clientOn.Close() })
		clientOn.SeedAccepted(f.nodeClaim.RunID, f.nodeClaim.Request, f.nodeClaim.Accepted.Spec, f.nodeClaim.Accepted.Plan, f.nodeClaim.Accepted.PlanHash, f.acceptedGen)

		clientOff, err := client.NewNodeHostClient(client.EngineOptions{
			URL:    "http://local",
			HTTP:   &http.Client{Transport: localHostRoundTripper{f.serverOff.Handler()}},
			Bearer: func(context.Context) (string, error) { return f.nodeBearer, nil },
		}, "run", "job-a")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = clientOff.Close() })

		principal, err := clientOn.Principal(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		runInput, err := nodehost.NewRunInput(f.nodeClaim)
		if err != nil {
			t.Fatal(err)
		}
		ctrlOn, err := client.NewEngineClient(client.EngineOptions{
			URL:    "http://local",
			HTTP:   &http.Client{Transport: localHostRoundTripper{f.server.Handler()}},
			Bearer: func(context.Context) (string, error) { return f.nodeBearer, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		ctrlOff, err := client.NewEngineClient(client.EngineOptions{
			URL:    "http://local",
			HTTP:   &http.Client{Transport: localHostRoundTripper{f.serverOff.Handler()}},
			Bearer: func(context.Context) (string, error) { return f.nodeBearer, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		storeOn, err := nodehost.NewRemoteHostStore(ctrlOn, clientOn, f.nodeClaim.UnitID, func() bool { return false })
		if err != nil {
			t.Fatal(err)
		}
		storeOff, err := nodehost.NewRemoteHostStore(ctrlOff, clientOff, f.nodeClaim.UnitID, func() bool { return false })
		if err != nil {
			t.Fatal(err)
		}
		inputsOn, err := runners.NativeInputs(t.Context(), storeOn, f.nodeClaim, principal, runInput)
		if err != nil {
			t.Fatalf("NativeInputs ON: %v", err)
		}
		inputsOff, err := runners.NativeInputs(t.Context(), storeOff, f.nodeClaim, principal, runInput)
		if err != nil {
			t.Fatalf("NativeInputs OFF: %v", err)
		}
		if !reflect.DeepEqual(inputsOn.Run.Accepted, inputsOff.Run.Accepted) || !reflect.DeepEqual(inputsOn.Node, inputsOff.Node) {
			t.Fatal("runners.NativeInputs differed between omission ON and OFF")
		}
		sOn, err := clientOn.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatal(err)
		}
		sOff, err := clientOff.ReadSnapshot(t.Context(), "run")
		if err != nil {
			t.Fatal(err)
		}
		srcOn, err := source.ForExecution(*sOn.Run.Spec)
		if err != nil {
			t.Fatal(err)
		}
		srcOff, err := source.ForExecution(*sOff.Run.Spec)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(srcOn, srcOff) {
			t.Fatal("source.ForExecution differed between omission ON and OFF")
		}
		nodeOn, err := clientOn.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "job-a"})
		if err != nil {
			t.Fatal(err)
		}
		nodeOff, err := clientOff.ReadNode(t.Context(), runspec.NodeRef{RunID: "run", NodeID: "job-a"})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(nodeOn, nodeOff) {
			t.Fatal("ReadNode differed between omission ON and OFF")
		}
		pcOn, err := clientOn.ProcessClient(t.Context(), principal, "job-a")
		if err != nil {
			t.Fatal(err)
		}
		pcOff, err := clientOff.ProcessClient(t.Context(), principal, "job-a")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(pcOn.SecretNames(), pcOff.SecretNames()) {
			t.Fatalf("ProcessClient.SecretNames differed: on=%v off=%v", pcOn.SecretNames(), pcOff.SecretNames())
		}
	})

	t.Run("startup snapshot preserves legacy expansions while scoping nodes to target and ancestors", func(t *testing.T) {
		f := newNodeOmissionFixtureOn(t, open)
		reg := runspec.SecretRegistration{Version: 1}
		regBytes, err := json.Marshal(reg)
		if err != nil {
			t.Fatal(err)
		}
		ancBody := []byte(`{"jobs":[{"id":"job-a","steps":[{"id":"step-a"}]}]}`)
		ancHash, err := runspec.CanonicalHash(struct {
			Body         json.RawMessage
			Registration runspec.SecretRegistration
		}{ancBody, reg})
		if err != nil {
			t.Fatal(err)
		}
		unrelBody := []byte(`{"jobs":[{"id":"job-z","steps":[{"id":"s"}]}]}`)
		unrelHash, err := runspec.CanonicalHash(struct {
			Body         json.RawMessage
			Registration runspec.SecretRegistration
		}{unrelBody, reg})
		if err != nil {
			t.Fatal(err)
		}
		engineSQL(t, f.store, `INSERT INTO nodes(team,run_id,node_id,status,outcome,finished_at,spec_json,execution_json,state_seq,generation,expansion_body,expansion_digest,expansion_registration) VALUES ('a','run','gen-parent','done','success',1,?,?,1,1,?,?,?)`,
			[]byte(`{"id":"gen-parent","steps":[{"id":"s"}]}`), []byte(`{}`), ancBody, string(ancHash), regBytes)
		engineSQL(t, f.store, `UPDATE nodes SET expansion_body=?,expansion_digest=?,expansion_registration=? WHERE team='a' AND run_id='run' AND node_id='job-b'`,
			unrelBody, string(unrelHash), regBytes)

		omittedRec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		if omittedRec.Code != http.StatusOK || omittedRec.Header().Get(localhostwire.AcceptedOmittedHeader) != f.identity {
			t.Fatalf("ancestry read failed: status=%d omitted=%q", omittedRec.Code, omittedRec.Header().Get(localhostwire.AcceptedOmittedHeader))
		}
		snap := decodeNodeSnapshot(t, omittedRec)
		if len(snap.Expansions) != 2 {
			t.Fatalf("expected legacy run-wide expansions (2), got %+v", snap.Expansions)
		}
		foundAncExp, foundUnrelExp := false, false
		for _, exp := range snap.Expansions {
			if exp.Source.NodeID == "gen-parent" {
				foundAncExp = true
			}
			if exp.Source.NodeID == "job-b" {
				foundUnrelExp = true
			}
		}
		if !foundAncExp || !foundUnrelExp {
			t.Fatalf("missing expected expansions in legacy shape: %+v", snap.Expansions)
		}
		foundParent := false
		for _, n := range snap.Nodes {
			if n.Ref.NodeID == "gen-parent" {
				foundParent = true
			}
			if n.Ref.NodeID == "job-b" {
				t.Fatal("unrelated sibling node job-b leaked into job-a startup snapshot")
			}
		}
		if !foundParent {
			t.Fatal("ancestor generator node gen-parent missing from startup snapshot")
		}
	})

	t.Run("old and new runners mask non-ancestor expansion secret values with omission on and off", func(t *testing.T) {
		const nonAncestorSecret = "non-ancestor-secret-value-42"
		type legacyRunSnapshot struct {
			Run        runstate.RunRow                 `json:"Run"`
			Nodes      []runstate.NodeRow              `json:"Nodes"`
			Expansions []runstate.AcceptedExpansionRow `json:"Expansions"`
			StoreNow   time.Time                       `json:"StoreNow"`
		}
		type legacyLocalNodeSnapshot struct {
			legacyRunSnapshot
			ArtifactSources map[string]blob.RecordKey `json:"artifact_sources,omitempty"`
			RecoverySource  *runstate.NodeRow         `json:"recovery_source,omitempty"`
		}
		for _, tc := range []struct {
			name        string
			omitOn      bool
			seed        bool
			legacyWire  bool
			wantOmitted bool
		}{
			{name: "old_runner_full_no_offer_omission_on", omitOn: true, seed: false, legacyWire: true, wantOmitted: false},
			{name: "old_runner_full_no_offer_omission_off", omitOn: false, seed: false, legacyWire: true, wantOmitted: false},
			{name: "new_runner_omission_on_held", omitOn: true, seed: true, legacyWire: false, wantOmitted: true},
			{name: "new_runner_omission_off", omitOn: false, seed: false, legacyWire: false, wantOmitted: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newNodeOmissionFixtureOn(t, open)
				unrelReg, err := runspec.BuildSecretRegistration(runspec.Request{}, runspec.Resolved{
					SecretRegistration: runspec.SecretRegistration{
						Defaults: []runspec.SecretValue{{Raw: nonAncestorSecret}},
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				unrelRegBytes, err := json.Marshal(unrelReg)
				if err != nil {
					t.Fatal(err)
				}
				unrelBody := []byte(`{"jobs":[{"id":"job-z-non-ancestor","steps":[{"id":"s"}]}]}`)
				unrelHash, err := runspec.CanonicalHash(struct {
					Body         json.RawMessage
					Registration runspec.SecretRegistration
				}{unrelBody, unrelReg})
				if err != nil {
					t.Fatal(err)
				}
				engineSQL(t, f.store, `UPDATE nodes SET expansion_body=?,expansion_digest=?,expansion_registration=? WHERE team='a' AND run_id='run' AND node_id='job-b'`,
					unrelBody, string(unrelHash), unrelRegBytes)

				handler := f.server.Handler()
				if !tc.omitOn {
					handler = f.serverOff.Handler()
				}
				omittedCount := 0
				snapshotReads := 0
				transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if tc.legacyWire && strings.HasSuffix(r.URL.Path, "/snapshot") && r.Header.Get(localhostwire.AcceptedHeldHeader) != "" {
						t.Errorf("old runner unexpectedly sent %s", localhostwire.AcceptedHeldHeader)
					}
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, r)
					resp := rec.Result()
					if strings.HasSuffix(r.URL.Path, "/snapshot") {
						snapshotReads++
						if resp.Header.Get(localhostwire.AcceptedGenerationHeader) != "" {
							t.Errorf("snapshot unexpectedly emitted %s=%q", localhostwire.AcceptedGenerationHeader, resp.Header.Get(localhostwire.AcceptedGenerationHeader))
						}
						if resp.Header.Get(localhostwire.AcceptedOmittedHeader) != "" {
							omittedCount++
						}
						if tc.legacyWire && resp.StatusCode == http.StatusOK {
							raw, err := io.ReadAll(resp.Body)
							_ = resp.Body.Close()
							if err != nil {
								return nil, err
							}
							var decoded legacyLocalNodeSnapshot
							if err := json.Unmarshal(raw, &decoded); err != nil {
								return nil, err
							}
							reencoded, err := json.Marshal(decoded)
							if err != nil {
								return nil, err
							}
							resp.Body = io.NopCloser(bytes.NewReader(reencoded))
							resp.ContentLength = int64(len(reencoded))
						}
					}
					return resp, nil
				})
				hostClient, err := client.NewNodeHostClient(client.EngineOptions{
					URL:    "http://local",
					HTTP:   &http.Client{Transport: transport},
					Bearer: func(context.Context) (string, error) { return f.nodeBearer, nil },
				}, "run", "job-a")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = hostClient.Close() })
				if tc.seed {
					hostClient.SeedAccepted(f.nodeClaim.RunID, f.nodeClaim.Request, f.nodeClaim.Accepted.Spec, f.nodeClaim.Accepted.Plan, f.nodeClaim.Accepted.PlanHash, f.acceptedGen)
				}
				ctrlClient, err := client.NewEngineClient(client.EngineOptions{
					URL:    "http://local",
					HTTP:   &http.Client{Transport: transport},
					Bearer: func(context.Context) (string, error) { return f.nodeBearer, nil },
				})
				if err != nil {
					t.Fatal(err)
				}
				remoteStore, err := nodehost.NewRemoteHostStore(ctrlClient, hostClient, f.nodeClaim.UnitID, func() bool { return false })
				if err != nil {
					t.Fatal(err)
				}
				principal, err := hostClient.Principal(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				runInput, err := nodehost.NewRunInput(f.nodeClaim)
				if err != nil {
					t.Fatal(err)
				}
				inputs, err := runners.NativeInputs(t.Context(), remoteStore, f.nodeClaim, principal, runInput)
				if err != nil {
					t.Fatalf("NativeInputs: %v", err)
				}

				masker := secrets.NewMasker()
				var maskedOutput string
				executed := false
				rawOutput := "output leaked " + nonAncestorSecret + " tail"
				host := &nodehost.ClaimedNodeHost{
					Store:     remoteStore,
					Lease:     lease.Keeper{Interval: time.Second, Lease: 5 * time.Second},
					Masker:    masker,
					Masks:     nodehost.NewMaskRegistry(masker),
					Admission: nodehost.ComposeStartGate(remoteStore, nil, false),
					Acquire: func(_ context.Context, spec source.Spec, _ source.Options) (*source.Entry, error) {
						return &source.Entry{
							Engine:  engine.Resolved{Identity: inputs.Node.Engine.Identity},
							RepoKey: spec.RepoKey,
							SHA:     spec.SHA,
						}, nil
					},
					Executor: nodeHostFunc(func(context.Context, nodehost.NodeInput) error {
						executed = true
						maskedOutput = masker.Mask(rawOutput)
						return errors.New("executor error with " + nonAncestorSecret)
					}),
				}
				execErr := host.Execute(t.Context(), inputs.Node)
				if !executed {
					t.Fatalf("hosted executor did not run; Execute error = %v", execErr)
				}
				if execErr == nil {
					t.Fatal("expected fake executor error")
				}
				if strings.Contains(execErr.Error(), nonAncestorSecret) {
					t.Fatalf("hosted error leaked non-ancestor expansion secret: %v", execErr)
				}
				if maskedOutput == "" || maskedOutput == rawOutput || strings.Contains(maskedOutput, nonAncestorSecret) {
					t.Fatalf("hosted output leaked non-ancestor expansion secret: %q", maskedOutput)
				}
				if tc.wantOmitted && omittedCount == 0 {
					t.Fatal("expected omitted snapshot reads when omission is enabled and held")
				}
				if !tc.wantOmitted && omittedCount != 0 {
					t.Fatalf("expected zero omitted snapshot reads, got %d", omittedCount)
				}
				if snapshotReads == 0 {
					t.Fatal("expected snapshot responses to be observed")
				}
			})
		}
	})

	t.Run("draining cancel-requested job and run return full snapshot without omission", func(t *testing.T) {
		f := newNodeOmissionFixtureOn(t, open)
		nowNS := f.now().UnixNano()
		engineSQL(t, f.store, `UPDATE nodes SET cancel_requested_at=? WHERE team='a' AND run_id='run' AND node_id='job-a'`, nowNS)
		rec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
			t.Fatalf("cancel-requested node: status=%d omitted=%q", rec.Code, rec.Header().Get(localhostwire.AcceptedOmittedHeader))
		}
		snap := decodeNodeSnapshot(t, rec)
		if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
			t.Fatal("cancel-requested node did not return full snapshot")
		}

		engineSQL(t, f.store, `UPDATE nodes SET cancel_requested_at=NULL WHERE team='a' AND run_id='run' AND node_id='job-a'`)
		engineSQL(t, f.store, `UPDATE runs SET cancel_requested_at=? WHERE team='a' AND id='run'`, nowNS)
		rec = doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
			t.Fatalf("cancel-requested run: status=%d omitted=%q", rec.Code, rec.Header().Get(localhostwire.AcceptedOmittedHeader))
		}
		snap = decodeNodeSnapshot(t, rec)
		if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
			t.Fatal("cancel-requested run did not return full snapshot")
		}
	})

	claimAndExchangeNode := func(t *testing.T, f *nodeOmissionFixture, jobID string) (bearer, genHeader string, claim controllerwire.ClaimedUnit) {
		t.Helper()
		body, err := json.Marshal(controllerwire.ClaimRequest{
			RunnerVersion: "v1",
			Kinds:         []capability.UnitKind{capability.UnitNode},
			RunID:         "run",
			JobID:         jobID,
		})
		if err != nil {
			t.Fatal(err)
		}
		claimRec := engineClaimHTTP(t, f.server.Handler(), f.launcherRaw, "POST", "/api/v1/launcher/claim", string(body), http.StatusOK)
		var claimResp controllerwire.ClaimResponse
		if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil || claimResp.Claim == nil {
			t.Fatalf("claim %s: %s (%v)", jobID, claimRec.Body.String(), err)
		}
		exchRec := engineClaimHTTP(t, f.server.Handler(), claimResp.Claim.Capability, "POST", "/api/v1/claims/exchange", `{}`, http.StatusOK)
		var exchResp controllerwire.ExchangeResponse
		if err := json.Unmarshal(exchRec.Body.Bytes(), &exchResp); err != nil {
			t.Fatalf("exchange %s: %v", jobID, err)
		}
		return exchResp.Claim.Capability, exchRec.Header().Get(localhostwire.AcceptedGenerationHeader), exchResp.Claim
	}

	t.Run("legacy unverified record, column mismatch, and replacement award never omit", func(t *testing.T) {
		t.Run("zero plan_accepted_generation falls back on live read", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			engineSQL(t, f.store, `UPDATE runs SET plan_accepted_generation=0 WHERE team='a' AND id='run'`)
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
			if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || rec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
				t.Fatalf("zero gen omitted: status=%d headers=%+v", rec.Code, rec.Header())
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatal("zero gen did not return full snapshot")
			}
		})

		t.Run("positive-generation legacy secret_registration version 0 excluded at award and forged held header ignored", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			var specJSON string
			if err := teststore.SQL(t, f.store).QueryRowContext(t.Context(), `SELECT spec_json FROM runs WHERE team='a' AND id='run'`).Scan(&specJSON); err != nil {
				t.Fatal(err)
			}
			legacySpec := strings.Replace(specJSON, `"secret_registration":{"version":1`, `"secret_registration":{"version":0`, 1)
			if legacySpec == specJSON {
				t.Fatal("failed to craft legacy spec_json")
			}
			engineSQL(t, f.store, `UPDATE runs SET spec_json=? WHERE team='a' AND id='run'`, []byte(legacySpec))
			bearer, genHdr, _ := claimAndExchangeNode(t, f, "job-b")
			if genHdr != "" {
				t.Fatalf("legacy v0 award unexpectedly advertised %s=%q", localhostwire.AcceptedGenerationHeader, genHdr)
			}
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), bearer, "run", "job-b", f.identity)
			if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
				t.Fatalf("legacy record omitted: status=%d omitted=%q", rec.Code, rec.Header().Get(localhostwire.AcceptedOmittedHeader))
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatal("legacy record did not return full snapshot")
			}
		})

		t.Run("column spec_hash mismatch falls back on live read and excluded at award", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			fakeHash := strings.Repeat("f", 64)
			engineSQL(t, f.store, `UPDATE runs SET spec_hash=? WHERE team='a' AND id='run'`, fakeHash)
			mismatchedID := localhostwire.AcceptedIdentity{
				RunID:       "run",
				RequestHash: string(f.nodeClaim.Request.Hash),
				SpecHash:    fakeHash,
				PlanHash:    string(f.nodeClaim.Accepted.PlanHash),
				Generation:  f.acceptedGen,
			}.Format()
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", mismatchedID)
			if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
				t.Fatalf("column mismatch omitted: status=%d omitted=%q", rec.Code, rec.Header().Get(localhostwire.AcceptedOmittedHeader))
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatal("column mismatch did not return full snapshot")
			}
			bearer, genHdr, _ := claimAndExchangeNode(t, f, "job-b")
			if genHdr != "" {
				t.Fatalf("column mismatch award advertised %s=%q", localhostwire.AcceptedGenerationHeader, genHdr)
			}
			recB := doNodeSnapshotHTTP(t, f.server.Handler(), bearer, "run", "job-b", mismatchedID)
			if recB.Code != http.StatusOK || recB.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
				t.Fatalf("column mismatch new award omitted: status=%d omitted=%q", recB.Code, recB.Header().Get(localhostwire.AcceptedOmittedHeader))
			}
		})

		t.Run("missing legacy secret_registration key excluded at award without NULL scan error", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			var specJSON []byte
			if err := teststore.SQL(t, f.store).QueryRowContext(t.Context(), `SELECT spec_json FROM runs WHERE team='a' AND id='run'`).Scan(&specJSON); err != nil {
				t.Fatal(err)
			}
			var raw map[string]any
			if err := json.Unmarshal(specJSON, &raw); err != nil {
				t.Fatal(err)
			}
			resolved := raw["resolved"].(map[string]any)
			delete(resolved, "secret_registration")
			legacyBytes, err := json.Marshal(raw)
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, f.store, `UPDATE runs SET spec_json=? WHERE team='a' AND id='run'`, legacyBytes)
			bearer, genHdr, _ := claimAndExchangeNode(t, f, "job-b")
			if genHdr != "" {
				t.Fatalf("missing legacy secret_registration award advertised %s=%q", localhostwire.AcceptedGenerationHeader, genHdr)
			}
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), bearer, "run", "job-b", f.identity)
			if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || rec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
				t.Fatalf("missing legacy field failed: status=%d headers=%+v body=%s", rec.Code, rec.Header(), rec.Body.String())
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatal("missing legacy field did not return full snapshot")
			}
		})

		t.Run("malformed spec_json fails closed on full read while omitted fast path does not read blob", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			query := `UPDATE runs SET spec_json=?,plan_json=? WHERE team='a' AND id='run'`
			if f.store.Dialect() == store.DialectPostgres {
				query = `UPDATE runs SET spec_json=$1,plan_json=$2 WHERE team='a' AND id='run'`
			}
			if _, err := teststore.SQL(t, f.store).ExecContext(t.Context(), query, []byte(`{bad-json`), []byte(`{bad-json`)); err != nil {
				t.Fatal(err)
			}
			omittedRec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
			if omittedRec.Code != http.StatusOK || omittedRec.Header().Get(localhostwire.AcceptedOmittedHeader) != f.identity {
				t.Fatalf("omitted fast path read malformed blobs instead of skipping them: status=%d headers=%+v body=%s", omittedRec.Code, omittedRec.Header(), omittedRec.Body.String())
			}
			for _, h := range []http.Handler{f.server.Handler(), f.serverOff.Handler()} {
				rec := doNodeSnapshotHTTP(t, h, f.nodeBearer, "run", "job-a")
				if rec.Code == http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || rec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
					t.Fatalf("malformed spec_json unexpectedly succeeded on full read: status=%d headers=%+v", rec.Code, rec.Header())
				}
			}
		})

		t.Run("malformed plan_json fails closed on full read without omission", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			engineSQL(t, f.store, `UPDATE runs SET plan_json=? WHERE team='a' AND id='run'`, []byte(`{bad-json`))
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a")
			if rec.Code == http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || rec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
				t.Fatalf("malformed plan_json unexpectedly succeeded on full read: status=%d headers=%+v", rec.Code, rec.Header())
			}
		})

		t.Run("protected job-level secret argument in plan_json stays inline without omission", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			plan := nodewire.PlanDoc{
				Jobs: []nodewire.JobSpec{
					{
						ID:        "job-a",
						Steps:     []nodewire.StepSpec{{ID: "step-a"}},
						Arguments: []nodewire.ArgumentDescription{{Name: "api_key", Type: "string", Secret: true}},
					},
					{ID: "job-b", Steps: []nodewire.StepSpec{{ID: "step-b"}}},
				},
			}
			planBytes, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			planHash, err := runspec.CanonicalHash(json.RawMessage(planBytes))
			if err != nil {
				t.Fatal(err)
			}
			var storedSpecBytes []byte
			if err := teststore.SQL(t, f.store).QueryRowContext(t.Context(), `SELECT spec_json FROM runs WHERE team='a' AND id='run'`).Scan(&storedSpecBytes); err != nil {
				t.Fatal(err)
			}
			var reSpec runspec.Spec
			if err := json.Unmarshal(storedSpecBytes, &reSpec); err != nil {
				t.Fatal(err)
			}
			reSpec.PlanHash = planHash
			reSpec.Hash, err = runspec.CanonicalHash(reSpec)
			if err != nil {
				t.Fatal(err)
			}
			reSpecBytes, err := json.Marshal(reSpec)
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, f.store, `UPDATE runs SET spec_json=?,spec_hash=?,plan_json=?,plan_hash=? WHERE team='a' AND id='run'`,
				reSpecBytes, string(reSpec.Hash), planBytes, string(planHash))
			jobASpecBytes, err := json.Marshal(plan.Jobs[0])
			if err != nil {
				t.Fatal(err)
			}
			jobASpecHash, err := runspec.CanonicalHash(plan.Jobs[0])
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, f.store, `UPDATE nodes SET spec_json=?,spec_hash=? WHERE team='a' AND run_id='run' AND node_id='job-a'`,
				jobASpecBytes, string(jobASpecHash))
			reID := localhostwire.AcceptedIdentity{
				RunID:       "run",
				RequestHash: string(f.nodeClaim.Request.Hash),
				SpecHash:    string(reSpec.Hash),
				PlanHash:    string(planHash),
				Generation:  f.acceptedGen,
			}.Format()
			bearer, genHdr, _ := claimAndExchangeNode(t, f, "job-b")
			if genHdr != "" {
				t.Fatalf("job-level secret argument award advertised %s=%q", localhostwire.AcceptedGenerationHeader, genHdr)
			}
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), bearer, "run", "job-b", reID)
			if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || rec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
				t.Fatalf("job-level secret argument omitted: status=%d headers=%+v", rec.Code, rec.Header())
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatal("job-level secret argument did not return full snapshot")
			}
		})

		t.Run("replacement award on reclaim evaluates fresh and never inherits prior StartupOmission", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			var specJSON string
			if err := teststore.SQL(t, f.store).QueryRowContext(t.Context(), `SELECT spec_json FROM runs WHERE team='a' AND id='run'`).Scan(&specJSON); err != nil {
				t.Fatal(err)
			}
			legacySpec := strings.Replace(specJSON, `"secret_registration":{"version":1`, `"secret_registration":{"version":0`, 1)
			engineSQL(t, f.store, `UPDATE runs SET spec_json=? WHERE team='a' AND id='run'`, []byte(legacySpec))
			engineSQL(t, f.store, `UPDATE nodes SET status='pending',claimed_by=NULL,capability_prefix='',lease_expires_at=NULL,ready_at=? WHERE team='a' AND run_id='run' AND node_id='job-a'`, f.now().UnixNano())
			replacementBearer, genHdr, replacementClaim := claimAndExchangeNode(t, f, "job-a")
			if replacementClaim.Binding.Generation <= f.nodeClaim.Binding.Generation {
				t.Fatalf("expected higher generation on replacement award, got %d <= %d", replacementClaim.Binding.Generation, f.nodeClaim.Binding.Generation)
			}
			if genHdr != "" {
				t.Fatalf("replacement award on legacy run inherited %s=%q", localhostwire.AcceptedGenerationHeader, genHdr)
			}
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), replacementBearer, "run", "job-a", f.identity)
			if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
				t.Fatalf("replacement award unexpectedly omitted: status=%d omitted=%q", rec.Code, rec.Header().Get(localhostwire.AcceptedOmittedHeader))
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatal("replacement award did not return full snapshot")
			}
		})
	})

	t.Run("actual stored plan_json argument envelope with public default returns full reply", func(t *testing.T) {
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		cipher, err := secrets.NewCipher(bytes.Repeat([]byte{77}, secrets.KeySize))
		if err != nil {
			t.Fatal(err)
		}
		e, tenant := engineRuntimeStoreOn(t, open, teststore.WithClock(func() time.Time { return now }), store.WithPolicies(func(*store.Store) (store.Policies, error) {
			return store.Policies{RunEnvironment: cipher}, nil
		}))
		engineSQL(t, e.Store, `UPDATE triggers SET expires_at=? WHERE team='a' AND id='run'`, now.Add(time.Hour).UnixNano())
		if _, err := tenant.RecordCreditGrant(t.Context(), store.CreditGrantRequest{
			Kind: store.CreditGrantFree, AmountMicro: 100_000_000, Reference: "pub-plan-env-fix", CreatedBy: "fixture",
		}); err != nil {
			t.Fatal(err)
		}
		engineRuntimeClaim(t, e, capability.UnitNode)
		engineSQL(t, e.Store, `DELETE FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`)
		e.claimProfiles = engineProfileFake{}
		e.RunnerPolicy = runnerAdmissionFunc(func(context.Context, string) error { return nil })

		ownerAward, err := e.Store.AsOperator().ClaimUnit(t.Context(), store.UnitDemand{
			CapabilityPrefix: "runner",
			Target:           &store.UnitRef{Kind: capability.UnitTrigger, RunID: "run"},
		})
		if err != nil {
			t.Fatal(err)
		}
		ownerPrincipal, err := e.Store.AsOperator().LookupCapability(t.Context(), sha256.Sum256(ownerAward.Bearer))
		if err != nil {
			t.Fatal(err)
		}
		commit := "0123456789abcdef0123456789abcdef01234567"
		sealedReq, err := runspec.SealRequest(runspec.Request{
			Version:       1,
			Team:          "a",
			Pipeline:      "ci",
			Mode:          runspec.IntakeExecute,
			Dispatch:      runspec.DispatchController,
			Origin:        runspec.OriginTrigger,
			Git:           runspec.Git{Repository: runspec.Repository{Key: "gh:1"}, SHA: commit},
			Source:        runspec.Source{Ref: commit},
			RequestedArgs: map[string]string{},
			SecretArgs:    runspec.Optional[[]string]{Set: true, Value: []string{}},
		}, runspec.IntakeFacts{
			RunID:      "run",
			AdmittedAt: now,
			Provenance: assertedProvenance(t, "ci", "", commit),
		})
		if err != nil {
			t.Fatal(err)
		}
		reqBytes, err := json.Marshal(sealedReq)
		if err != nil {
			t.Fatal(err)
		}
		engineSQL(t, e.Store, `UPDATE runs SET request_json=?,request_hash=? WHERE team='a' AND id='run'`, reqBytes, string(sealedReq.Hash))
		pubDefault := "us-east-1"
		jobArg := nodewire.ArgumentDescription{Name: "region", Type: "string", Default: &pubDefault, Secret: false}
		staticDecl := jobArg
		staticDecl.JobID = "job-pub-def"
		plan := nodewire.PlanDoc{
			Jobs: []nodewire.JobSpec{{
				ID:        "job-pub-def",
				Steps:     []nodewire.StepSpec{{ID: "s"}},
				Arguments: []nodewire.ArgumentDescription{jobArg},
			}},
		}
		planBytes, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		declarations := runspec.CheckoutDeclarations{Version: 1}
		resolvedSettings, err := settings.ResolvePlan(settings.PlanInputs{Request: sealedReq, Declarations: declarations, Plan: plan})
		if err != nil {
			t.Fatal(err)
		}
		ownerActor := engineActor(capability.Authorized{
			Principal: ownerPrincipal,
			Binding:   ownerPrincipal.Capability.Binding,
			Target:    capability.Target{Team: "a", RunID: "run"},
		})
		if _, err := tenant.AcceptPlan(t.Context(), store.PlanAcceptance{
			RunID: "run",
			Actor: ownerActor,
			Seal: runspec.SealInput{
				Request:      sealedReq,
				Declarations: declarations,
				Plan:         planBytes,
				Now:          now,
				Resolved: runspec.Resolved{
					Engine:               engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}},
					ArgumentDeclarations: []nodewire.ArgumentDescription{staticDecl},
					Args:                 map[string]string{"region": pubDefault},
					SecretArgs:           []string{},
					Settings:             resolvedSettings,
					Guards:               runspec.Guards{Passed: true},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		var storedPlan string
		if err := teststore.SQL(t, e.Store).QueryRowContext(t.Context(), `SELECT plan_json FROM runs WHERE team='a' AND id='run'`).Scan(&storedPlan); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(storedPlan, "argument_document_version") || !strings.Contains(storedPlan, "sealed_arguments") {
			t.Fatalf("expected stored plan_json argument envelope for public default, got: %s", storedPlan)
		}
		if _, err := tenant.TransitionNode(t.Context(), store.ReadyNode{
			Ref:   runspec.NodeRef{RunID: "run", NodeID: "job-pub-def"},
			Actor: ownerActor,
		}); err != nil {
			t.Fatal(err)
		}
		engineSQL(t, e.Store, `UPDATE runs SET dispatch='controller' WHERE team='a' AND id='run'`)
		launcherRaw := engineHTTPRoot(t, e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
		srv := New(e.Store, slog.New(slog.NewTextHandler(io.Discard, nil))).WithEngineController(e.EngineController)
		claimRec := engineClaimHTTP(t, srv.Handler(), launcherRaw, "POST", "/api/v1/launcher/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
		var claimResp controllerwire.ClaimResponse
		if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil || claimResp.Claim == nil {
			t.Fatalf("claim pub-def: %s (%v)", claimRec.Body.String(), err)
		}
		exchRec := engineClaimHTTP(t, srv.Handler(), claimResp.Claim.Capability, "POST", "/api/v1/claims/exchange", `{}`, http.StatusOK)
		if exchRec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
			t.Fatalf("public-default enveloped plan leaked %s=%q", localhostwire.AcceptedGenerationHeader, exchRec.Header().Get(localhostwire.AcceptedGenerationHeader))
		}
		var exchResp controllerwire.ExchangeResponse
		if err := json.Unmarshal(exchRec.Body.Bytes(), &exchResp); err != nil {
			t.Fatal(err)
		}
		var gen int64
		if err := teststore.SQL(t, e.Store).QueryRowContext(t.Context(), `SELECT plan_accepted_generation FROM runs WHERE team='a' AND id='run'`).Scan(&gen); err != nil {
			t.Fatal(err)
		}
		forgedID := localhostwire.AcceptedIdentity{
			RunID:       "run",
			RequestHash: string(exchResp.Claim.Request.Hash),
			SpecHash:    string(exchResp.Claim.Accepted.Spec.Hash),
			PlanHash:    string(exchResp.Claim.Accepted.PlanHash),
			Generation:  gen,
		}.Format()
		rec := doNodeSnapshotHTTP(t, srv.Handler(), exchResp.Claim.Capability, "run", "job-pub-def", forgedID)
		if rec.Code != http.StatusOK || rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
			t.Fatalf("public-default enveloped plan omitted: status=%d headers=%+v", rec.Code, rec.Header())
		}
		snap := decodeNodeSnapshot(t, rec)
		if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
			t.Fatal("public-default enveloped plan did not return full Spec and Plan")
		}
	})

	t.Run("protected-argument run with encrypted sealed_arguments never omits", func(t *testing.T) {
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		cipher, err := secrets.NewCipher(bytes.Repeat([]byte{42}, secrets.KeySize))
		if err != nil {
			t.Fatal(err)
		}
		e, tenant := engineRuntimeStoreOn(t, open, teststore.WithClock(func() time.Time { return now }), store.WithPolicies(func(*store.Store) (store.Policies, error) {
			return store.Policies{RunEnvironment: cipher}, nil
		}))
		engineSQL(t, e.Store, `UPDATE triggers SET expires_at=? WHERE team='a' AND id='run'`, now.Add(time.Hour).UnixNano())
		if _, err := tenant.RecordCreditGrant(t.Context(), store.CreditGrantRequest{
			Kind: store.CreditGrantFree, AmountMicro: 100_000_000, Reference: "prot-fix", CreatedBy: "fixture",
		}); err != nil {
			t.Fatal(err)
		}
		engineRuntimeClaim(t, e, capability.UnitNode)
		engineSQL(t, e.Store, `DELETE FROM nodes WHERE team='a' AND run_id='run' AND node_id='job'`)
		e.claimProfiles = engineProfileFake{}
		e.RunnerPolicy = runnerAdmissionFunc(func(context.Context, string) error { return nil })

		ownerAward, err := e.Store.AsOperator().ClaimUnit(t.Context(), store.UnitDemand{
			CapabilityPrefix: "runner",
			Target:           &store.UnitRef{Kind: capability.UnitTrigger, RunID: "run"},
		})
		if err != nil {
			t.Fatal(err)
		}
		ownerPrincipal, err := e.Store.AsOperator().LookupCapability(t.Context(), sha256.Sum256(ownerAward.Bearer))
		if err != nil {
			t.Fatal(err)
		}
		commit := "0123456789abcdef0123456789abcdef01234567"
		sealedReq, err := runspec.SealRequest(runspec.Request{
			Version:       1,
			Team:          "a",
			Pipeline:      "ci",
			Mode:          runspec.IntakeExecute,
			Dispatch:      runspec.DispatchController,
			Origin:        runspec.OriginTrigger,
			Git:           runspec.Git{Repository: runspec.Repository{Key: "gh:1"}, SHA: commit},
			Source:        runspec.Source{Ref: commit},
			RequestedArgs: map[string]string{"secret_token": "super-secret-val"},
			SecretArgs:    runspec.Optional[[]string]{Set: true, Value: []string{"secret_token"}},
		}, runspec.IntakeFacts{
			RunID:      "run",
			AdmittedAt: now,
			Provenance: assertedProvenance(t, "ci", "", commit),
		})
		if err != nil {
			t.Fatal(err)
		}
		reqBytes, err := json.Marshal(sealedReq)
		if err != nil {
			t.Fatal(err)
		}
		engineSQL(t, e.Store, `UPDATE runs SET request_json=?,request_hash=? WHERE team='a' AND id='run'`, reqBytes, string(sealedReq.Hash))
		plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job-sec", Steps: []nodewire.StepSpec{{ID: "s"}}}}}
		planBytes, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		declarations := runspec.CheckoutDeclarations{Version: 1}
		resolvedSettings, err := settings.ResolvePlan(settings.PlanInputs{Request: sealedReq, Declarations: declarations, Plan: plan})
		if err != nil {
			t.Fatal(err)
		}
		ownerActor := engineActor(capability.Authorized{
			Principal: ownerPrincipal,
			Binding:   ownerPrincipal.Capability.Binding,
			Target:    capability.Target{Team: "a", RunID: "run"},
		})
		if _, err := tenant.AcceptPlan(t.Context(), store.PlanAcceptance{
			RunID: "run",
			Actor: ownerActor,
			Seal: runspec.SealInput{
				Request:      sealedReq,
				Declarations: declarations,
				Plan:         planBytes,
				Now:          now,
				Resolved: runspec.Resolved{
					Engine:               engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}},
					ArgumentDeclarations: []nodewire.ArgumentDescription{{Name: "secret_token", Type: "string", Secret: true}},
					Args:                 map[string]string{"secret_token": "super-secret-val"},
					SecretArgs:           []string{"secret_token"},
					Settings:             resolvedSettings,
					Guards:               runspec.Guards{Passed: true},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
		var storedSpec string
		if err := teststore.SQL(t, e.Store).QueryRowContext(t.Context(), `SELECT spec_json FROM runs WHERE team='a' AND id='run'`).Scan(&storedSpec); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(storedSpec, "sealed_arguments") {
			t.Fatalf("expected encrypted sealed_arguments in spec_json, got: %s", storedSpec)
		}
		if _, err := tenant.TransitionNode(t.Context(), store.ReadyNode{
			Ref:   runspec.NodeRef{RunID: "run", NodeID: "job-sec"},
			Actor: ownerActor,
		}); err != nil {
			t.Fatal(err)
		}
		engineSQL(t, e.Store, `UPDATE runs SET dispatch='controller' WHERE team='a' AND id='run'`)
		launcherRaw := engineHTTPRoot(t, e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
		srv := New(e.Store, slog.New(slog.NewTextHandler(io.Discard, nil))).WithEngineController(e.EngineController)
		claimRec := engineClaimHTTP(t, srv.Handler(), launcherRaw, "POST", "/api/v1/launcher/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
		var claimResp controllerwire.ClaimResponse
		if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil || claimResp.Claim == nil {
			t.Fatalf("claim protected: %s (%v)", claimRec.Body.String(), err)
		}
		exchRec := engineClaimHTTP(t, srv.Handler(), claimResp.Claim.Capability, "POST", "/api/v1/claims/exchange", `{}`, http.StatusOK)
		if exchRec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
			t.Fatalf("protected run exchange leaked %s=%q", localhostwire.AcceptedGenerationHeader, exchRec.Header().Get(localhostwire.AcceptedGenerationHeader))
		}
		var exchResp controllerwire.ExchangeResponse
		if err := json.Unmarshal(exchRec.Body.Bytes(), &exchResp); err != nil {
			t.Fatal(err)
		}
		var gen int64
		if err := teststore.SQL(t, e.Store).QueryRowContext(t.Context(), `SELECT plan_accepted_generation FROM runs WHERE team='a' AND id='run'`).Scan(&gen); err != nil {
			t.Fatal(err)
		}
		protID := localhostwire.AcceptedIdentity{
			RunID:       "run",
			RequestHash: string(exchResp.Claim.Request.Hash),
			SpecHash:    string(exchResp.Claim.Accepted.Spec.Hash),
			PlanHash:    string(exchResp.Claim.Accepted.PlanHash),
			Generation:  gen,
		}.Format()
		rec := doNodeSnapshotHTTP(t, srv.Handler(), exchResp.Claim.Capability, "run", "job-sec", protID)
		if rec.Code != http.StatusOK {
			t.Fatalf("protected snapshot status %d: %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || rec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
			t.Fatalf("protected run emitted omission headers: %+v", rec.Header())
		}
		snap := decodeNodeSnapshot(t, rec)
		if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
			t.Fatal("protected run did not return full Spec and Plan")
		}
	})

	t.Run("retry run keeping origin seal omits cleanly on retry run ID", func(t *testing.T) {
		f := newNodeOmissionFixtureOn(t, open)
		nowNS := f.now().UnixNano()
		engineSQL(t, f.store, `UPDATE nodes SET status='done',outcome='failed',claimed_by=NULL,lease_expires_at=NULL,capability_prefix='',ready_at=NULL,finished_at=? WHERE team='a' AND run_id='run'`, nowNS)
		if err := teststore.SeedRunFinish(f.store, t.Context(), "a", "run", "failed", "boom"); err != nil {
			t.Fatal(err)
		}
		retrierRaw, _, err := teststore.ProvisionCredential(t.Context(), f.store, capability.ProvisionSpec{
			Kind:           capability.ProvisionMember,
			AllowTeamAdmin: true,
			Team:           "a",
			Subject:        capability.Subject{Kind: capability.SubjectAccount, ID: "retrier"},
			Binding:        capability.Binding{Kind: capability.BindingNone},
			Grants:         []capability.Grant{capability.RunsControl, capability.RunsRead, capability.RunsWrite},
		})
		if err != nil {
			t.Fatal(err)
		}
		retryRec := engineClaimHTTP(t, f.server.Handler(), retrierRaw, "POST", "/api/v1/runs/run/retry", `{"mode":"all","idempotency_key":"omission-retry"}`, http.StatusOK)
		var created controllerwire.CreateRunResponse
		if err := json.Unmarshal(retryRec.Body.Bytes(), &created); err != nil || created.RunID == "" {
			t.Fatalf("retry create: %s (%v)", retryRec.Body.String(), err)
		}
		engineSQL(t, f.store, `UPDATE runs SET status='running' WHERE team='a' AND id=?`, created.RunID)
		engineSQL(t, f.store, `UPDATE triggers SET expires_at=? WHERE team='a' AND id=?`, f.now().Add(time.Hour).UnixNano(), created.RunID)
		engineSQL(t, f.store, `UPDATE nodes SET ready_at=?,queue_started_at=? WHERE team='a' AND run_id=?`, nowNS, nowNS, created.RunID)

		claimBody, err := json.Marshal(controllerwire.ClaimRequest{
			RunnerVersion: "v1",
			Kinds:         []capability.UnitKind{capability.UnitNode},
			RunID:         created.RunID,
			JobID:         "job-a",
		})
		if err != nil {
			t.Fatal(err)
		}
		claimRec := engineClaimHTTP(t, f.server.Handler(), f.launcherRaw, "POST", "/api/v1/launcher/claim", string(claimBody), http.StatusOK)
		var claimResp controllerwire.ClaimResponse
		if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil || claimResp.Claim == nil {
			t.Fatalf("retry claim: %s (%v)", claimRec.Body.String(), err)
		}
		if claimResp.Claim.RunID != created.RunID {
			t.Fatalf("expected claim for retry run %q, got %q", created.RunID, claimResp.Claim.RunID)
		}
		exchRec := engineClaimHTTP(t, f.server.Handler(), claimResp.Claim.Capability, "POST", "/api/v1/claims/exchange", `{}`, http.StatusOK)
		retryGenStr := exchRec.Header().Get(localhostwire.AcceptedGenerationHeader)
		retryGen, err := strconv.ParseInt(retryGenStr, 10, 64)
		if err != nil || retryGen <= 0 {
			t.Fatalf("retry exchange generation = %q, want positive integer", retryGenStr)
		}
		var exchResp controllerwire.ExchangeResponse
		if err := json.Unmarshal(exchRec.Body.Bytes(), &exchResp); err != nil {
			t.Fatal(err)
		}
		if exchResp.Claim.Request.Hash != f.nodeClaim.Request.Hash || exchResp.Claim.Accepted.Spec.Hash != f.nodeClaim.Accepted.Spec.Hash || exchResp.Claim.Accepted.PlanHash != f.nodeClaim.Accepted.PlanHash {
			t.Fatal("retry run did not carry origin seals")
		}
		retryID := localhostwire.AcceptedIdentity{
			RunID:       created.RunID,
			RequestHash: string(exchResp.Claim.Request.Hash),
			SpecHash:    string(exchResp.Claim.Accepted.Spec.Hash),
			PlanHash:    string(exchResp.Claim.Accepted.PlanHash),
			Generation:  retryGen,
		}.Format()
		sourceRunHeldID := localhostwire.AcceptedIdentity{
			RunID:       "run",
			RequestHash: string(exchResp.Claim.Request.Hash),
			SpecHash:    string(exchResp.Claim.Accepted.Spec.Hash),
			PlanHash:    string(exchResp.Claim.Accepted.PlanHash),
			Generation:  retryGen,
		}.Format()
		wrongGenID := localhostwire.AcceptedIdentity{
			RunID:       created.RunID,
			RequestHash: string(exchResp.Claim.Request.Hash),
			SpecHash:    string(exchResp.Claim.Accepted.Spec.Hash),
			PlanHash:    string(exchResp.Claim.Accepted.PlanHash),
			Generation:  retryGen + 1,
		}.Format()
		sourceHeldRec := doNodeSnapshotHTTP(t, f.server.Handler(), exchResp.Claim.Capability, created.RunID, claimResp.Claim.JobID, sourceRunHeldID)
		if sourceHeldRec.Code != http.StatusOK || sourceHeldRec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
			t.Fatalf("retry run omitted under source run held identity: %d %q", sourceHeldRec.Code, sourceHeldRec.Header().Get(localhostwire.AcceptedOmittedHeader))
		}
		if srcSnap := decodeNodeSnapshot(t, sourceHeldRec); srcSnap.Run.Spec == nil || len(srcSnap.Run.Plan) == 0 {
			t.Fatal("retry run under source held identity did not return full snapshot")
		}
		sourceBearerRec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, created.RunID, claimResp.Claim.JobID, retryID)
		if sourceBearerRec.Code == http.StatusOK {
			t.Fatalf("source award bearer unexpectedly accessed retry run snapshot: %d", sourceBearerRec.Code)
		}
		wrongGenRec := doNodeSnapshotHTTP(t, f.server.Handler(), exchResp.Claim.Capability, created.RunID, claimResp.Claim.JobID, wrongGenID)
		if wrongGenRec.Code != http.StatusOK || wrongGenRec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
			t.Fatalf("retry run omitted under wrong generation: %d %q", wrongGenRec.Code, wrongGenRec.Header().Get(localhostwire.AcceptedOmittedHeader))
		}
		okRec := doNodeSnapshotHTTP(t, f.server.Handler(), exchResp.Claim.Capability, created.RunID, claimResp.Claim.JobID, retryID)
		if okRec.Code != http.StatusOK || okRec.Header().Get(localhostwire.AcceptedOmittedHeader) != retryID {
			t.Fatalf("retry run did not omit: status=%d omitted=%q", okRec.Code, okRec.Header().Get(localhostwire.AcceptedOmittedHeader))
		}
		snap := decodeNodeSnapshot(t, okRec)
		if snap.Run.ID != created.RunID || snap.Run.Request.RunID != "run" || snap.Run.Lineage.RetryOf != "run" || snap.Run.Spec != nil || (len(snap.Run.Plan) != 0 && string(snap.Run.Plan) != "null") {
			t.Fatalf("unexpected retry omitted snapshot: id=%q origin=%q retry_of=%q spec=%v plan=%s", snap.Run.ID, snap.Run.Request.RunID, snap.Run.Lineage.RetryOf, snap.Run.Spec != nil, string(snap.Run.Plan))
		}
	})

	t.Run("authorization matrix fails identically with and without held header", func(t *testing.T) {
		assertRefusedIdentically := func(t *testing.T, h http.Handler, bearer, runID, jobID, identity string) int {
			t.Helper()
			withoutHint := doNodeSnapshotHTTP(t, h, bearer, runID, jobID)
			withHint := doNodeSnapshotHTTP(t, h, bearer, runID, jobID, identity)
			if withoutHint.Code == http.StatusOK || withHint.Code == http.StatusOK {
				t.Fatalf("expected refusal, got without=%d with=%d", withoutHint.Code, withHint.Code)
			}
			if withoutHint.Code != withHint.Code || withoutHint.Body.String() != withHint.Body.String() {
				t.Fatalf("refusal differed with held header:\nwithout (%d): %s\nwith    (%d): %s",
					withoutHint.Code, withoutHint.Body.String(), withHint.Code, withHint.Body.String())
			}
			if withHint.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || withHint.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
				t.Fatalf("refused response carried omission headers: %+v", withHint.Header())
			}
			return withHint.Code
		}

		t.Run("owner credential gets full response and never omits", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			rec := doNodeSnapshotHTTP(t, f.server.Handler(), f.ownerBearer, "run", "job-a", f.identity)
			if rec.Code != http.StatusOK {
				t.Fatalf("owner read status %d: %s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get(localhostwire.AcceptedOmittedHeader) != "" || rec.Header().Get(localhostwire.AcceptedGenerationHeader) != "" {
				t.Fatalf("owner read unexpectedly received omission headers: %+v", rec.Header())
			}
			snap := decodeNodeSnapshot(t, rec)
			if snap.Run.Spec == nil || len(snap.Run.Plan) == 0 {
				t.Fatal("owner read did not receive full Spec and Plan")
			}
		})

		t.Run("another job credential refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			claimB := engineClaimHTTP(t, f.server.Handler(), f.launcherRaw, "POST", "/api/v1/launcher/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
			var respB controllerwire.ClaimResponse
			if err := json.Unmarshal(claimB.Body.Bytes(), &respB); err != nil || respB.Claim == nil {
				t.Fatalf("claim job-b: %s (%v)", claimB.Body.String(), err)
			}
			exchB := engineClaimHTTP(t, f.server.Handler(), respB.Claim.Capability, "POST", "/api/v1/claims/exchange", `{}`, http.StatusOK)
			var exB controllerwire.ExchangeResponse
			if err := json.Unmarshal(exchB.Body.Bytes(), &exB); err != nil {
				t.Fatal(err)
			}
			assertRefusedIdentically(t, f.server.Handler(), exB.Claim.Capability, "run", "job-a", f.identity)
		})

		t.Run("another run credential refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			if err := teststore.SeedRun(f.store, t.Context(), "a", store.Run{RunSummary: runstate.RunSummary{ID: "run-other", Pipeline: "ci", Status: "running"}}); err != nil {
				t.Fatal(err)
			}
			engineSQL(t, f.store, `UPDATE runs SET dispatch='controller',plan_accepted_generation=1 WHERE team='a' AND id='run-other'`)
			engineSQL(t, f.store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a','run-other','job-a','pending',1,?,?)`,
				[]byte(`{"id":"job-a","steps":[{"id":"s"}]}`), []byte(`{}`))
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run-other", "job-a", f.identity)
		})

		t.Run("another team credential refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			teststore.SeedTeam(t, f.store, "b")
			otherTeamRaw := engineHTTPRoot(t, f.engine, "b", "other-team", []capability.Grant{capability.RunsRead, capability.NodesClaim})
			assertRefusedIdentically(t, f.server.Handler(), otherTeamRaw, "run", "job-a", f.identity)
		})

		t.Run("bootstrap, launcher, member, and node-host SDK credentials refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			claimB := engineClaimHTTP(t, f.server.Handler(), f.launcherRaw, "POST", "/api/v1/launcher/claim", `{"runner_version":"v1","kinds":["node"]}`, http.StatusOK)
			var respB controllerwire.ClaimResponse
			if err := json.Unmarshal(claimB.Body.Bytes(), &respB); err != nil || respB.Claim == nil {
				t.Fatal(claimB.Body.String())
			}
			assertRefusedIdentically(t, f.server.Handler(), respB.Claim.Capability, "run", "job-b", f.identity)
			assertRefusedIdentically(t, f.server.Handler(), f.launcherRaw, "run", "job-a", f.identity)

			memberRaw, _, err := teststore.ProvisionCredential(t.Context(), f.store, capability.ProvisionSpec{
				Kind:    capability.ProvisionMember,
				Team:    "a",
				Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "member-1"},
				Binding: capability.Binding{Kind: capability.BindingNone},
				Grants:  []capability.Grant{capability.RunsRead, capability.TeamAdmin},
			})
			if err != nil {
				t.Fatal(err)
			}
			assertRefusedIdentically(t, f.server.Handler(), memberRaw, "run", "job-a", f.identity)

			nodePrincipal, err := f.store.AsOperator().LookupCapability(t.Context(), sha256.Sum256([]byte(f.nodeBearer)))
			if err != nil {
				t.Fatal(err)
			}
			sdkIssued, err := f.store.AsOperator().DelegateCapability(t.Context(), capability.DelegateSpec{
				Parent:       nodePrincipal.Authority,
				Audience:     capability.NodeHost,
				Binding:      nodePrincipal.Capability.Binding,
				Grants:       []capability.Grant{capability.NodeReport},
				Repositories: nodePrincipal.Capability.Repositories,
				ExpiresAt:    nodePrincipal.Capability.ExpiresAt,
			})
			if err != nil {
				t.Fatal(err)
			}
			assertRefusedIdentically(t, f.server.Handler(), sdkIssued.Raw, "run", "job-a", f.identity)
		})

		t.Run("stale generation refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			engineSQL(t, f.store, `UPDATE nodes SET generation=generation+1 WHERE team='a' AND run_id='run' AND node_id='job-a'`)
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
			held := &store.AcceptedDocumentsIdentity{
				RequestHash: string(f.nodeClaim.Request.Hash),
				SpecHash:    string(f.nodeClaim.Accepted.Spec.Hash),
				PlanHash:    string(f.nodeClaim.Accepted.PlanHash),
				Generation:  f.acceptedGen,
			}
			authRef := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: f.nodePrefix}
			if _, err := f.tenant.ReadNodeStartup(t.Context(), authRef, runspec.NodeRef{RunID: "run", NodeID: "job-a"}, held); err == nil {
				t.Fatal("direct ReadNodeStartup unexpectedly authorized stale generation")
			}
		})

		t.Run("stale holder refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			engineSQL(t, f.store, `UPDATE nodes SET claimed_by='other-pod' WHERE team='a' AND run_id='run' AND node_id='job-a'`)
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		})

		t.Run("started job with zero-bound award succeeds for full and omitted reads", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			mayStartBody, err := json.Marshal(localhostwire.LocalCapacityRequest{
				Binding: runstate.CapacityBinding{
					RunID:      "run",
					NodeID:     "job-a",
					Generation: f.nodeClaim.Binding.Generation,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			engineClaimHTTP(t, f.server.Handler(), f.nodeBearer, "POST", "/api/v1/runs/run/local-host/may-start", string(mayStartBody), http.StatusOK)

			zero := runspec.AttemptOrdinal(0)
			startBody, err := json.Marshal(runstate.NodeCommandPayload{
				To:            runstate.NodeRunning,
				Cause:         runstate.CauseStart,
				SourceAttempt: &zero,
			})
			if err != nil {
				t.Fatal(err)
			}
			engineClaimHTTP(t, f.server.Handler(), f.nodeBearer, "POST", "/api/v1/runs/run/local-host/nodes/job-a/transition", string(startBody), http.StatusOK)

			var status string
			var attempt int64
			if err := teststore.SQL(t, f.store).QueryRowContext(t.Context(), `SELECT status,attempt FROM nodes WHERE team='a' AND run_id='run' AND node_id='job-a'`).Scan(&status, &attempt); err != nil {
				t.Fatal(err)
			}
			if status != string(runstate.StatusRunning) || attempt != 1 {
				t.Fatalf("expected running job at attempt 1, got status=%q attempt=%d", status, attempt)
			}
			if f.nodeClaim.Binding.Attempt != 0 {
				t.Fatalf("expected zero-bound award attempt, got %d", f.nodeClaim.Binding.Attempt)
			}

			fullRec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a")
			if fullRec.Code != http.StatusOK {
				t.Fatalf("started full read status %d: %s", fullRec.Code, fullRec.Body.String())
			}
			fullSnap := decodeNodeSnapshot(t, fullRec)
			if fullSnap.Run.Spec == nil || len(fullSnap.Run.Plan) == 0 || len(fullSnap.Nodes) != 1 || fullSnap.Nodes[0].Attempt != 1 {
				t.Fatalf("unexpected started full snapshot: spec=%v plan=%d nodes=%+v", fullSnap.Run.Spec != nil, len(fullSnap.Run.Plan), fullSnap.Nodes)
			}

			omittedRec := doNodeSnapshotHTTP(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
			if omittedRec.Code != http.StatusOK {
				t.Fatalf("started omitted read status %d: %s", omittedRec.Code, omittedRec.Body.String())
			}
			if got := omittedRec.Header().Get(localhostwire.AcceptedOmittedHeader); got != f.identity {
				t.Fatalf("started omitted header = %q, want %q", got, f.identity)
			}
			omittedSnap := decodeNodeSnapshot(t, omittedRec)
			if omittedSnap.Run.Spec != nil || (len(omittedSnap.Run.Plan) != 0 && string(omittedSnap.Run.Plan) != "null") || len(omittedSnap.Nodes) != 1 || omittedSnap.Nodes[0].Attempt != 1 {
				t.Fatalf("unexpected started omitted snapshot: spec=%v plan=%s nodes=%+v", omittedSnap.Run.Spec != nil, string(omittedSnap.Run.Plan), omittedSnap.Nodes)
			}
		})

		t.Run("stale attempt refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			var rawAuth []byte
			if err := teststore.SQL(t, f.store).QueryRowContext(t.Context(), `SELECT authority_json FROM capabilities WHERE prefix='`+f.nodePrefix+`'`).Scan(&rawAuth); err != nil {
				t.Fatal(err)
			}
			var rec store.CapabilityRecord
			if err := json.Unmarshal(rawAuth, &rec); err != nil {
				t.Fatal(err)
			}
			rec.Value.Binding.Attempt = 1
			updatedAuth, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			engineSQL(t, f.store, `UPDATE capabilities SET authority_json=? WHERE prefix=?`, updatedAuth, f.nodePrefix)
			engineSQL(t, f.store, `UPDATE nodes SET status='running',started_at=?,attempt=2 WHERE team='a' AND run_id='run' AND node_id='job-a'`, f.now().UnixNano())
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
			held := &store.AcceptedDocumentsIdentity{
				RequestHash: string(f.nodeClaim.Request.Hash),
				SpecHash:    string(f.nodeClaim.Accepted.Spec.Hash),
				PlanHash:    string(f.nodeClaim.Accepted.PlanHash),
				Generation:  f.acceptedGen,
			}
			authRef := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: f.nodePrefix}
			if _, err := f.tenant.ReadNodeStartup(t.Context(), authRef, runspec.NodeRef{RunID: "run", NodeID: "job-a"}, held); err == nil {
				t.Fatal("direct ReadNodeStartup unexpectedly authorized stale attempt")
			}
		})

		t.Run("mismatched live capability_prefix refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			engineSQL(t, f.store, `UPDATE nodes SET capability_prefix='rotated-prefix' WHERE team='a' AND run_id='run' AND node_id='job-a'`)
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
			held := &store.AcceptedDocumentsIdentity{
				RequestHash: string(f.nodeClaim.Request.Hash),
				SpecHash:    string(f.nodeClaim.Accepted.Spec.Hash),
				PlanHash:    string(f.nodeClaim.Accepted.PlanHash),
				Generation:  f.acceptedGen,
			}
			authRef := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: f.nodePrefix}
			if _, err := f.tenant.ReadNodeStartup(t.Context(), authRef, runspec.NodeRef{RunID: "run", NodeID: "job-a"}, held); err == nil {
				t.Fatal("direct ReadNodeStartup unexpectedly authorized mismatched capability_prefix")
			}
		})

		t.Run("expired lease refused identically under fixture clock", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			f.advance(24 * time.Hour)
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		})

		readNodeAward := func(t *testing.T, f *nodeOmissionFixture) store.CapabilityRecord {
			t.Helper()
			var data []byte
			query := `SELECT authority_json FROM capabilities WHERE prefix=?`
			if f.store.Dialect() == store.DialectPostgres {
				query = `SELECT authority_json FROM capabilities WHERE prefix=$1`
			}
			if err := teststore.SQL(t, f.store).QueryRowContext(t.Context(), query, f.nodePrefix).Scan(&data); err != nil {
				t.Fatal(err)
			}
			var record store.CapabilityRecord
			if err := json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}
			return record
		}

		for _, name := range []string{"wrong_run", "malformed_marker"} {
			t.Run("invalid_omission_marker_preserves_live_award/"+name, func(t *testing.T) {
				f := newNodeOmissionFixtureOn(t, open)
				record := readNodeAward(t, f)
				if record.StartupOmission == nil {
					t.Fatal("expected a marked job award")
				}
				var invalid any = "invalid marker"
				if name == "wrong_run" {
					marker := *record.StartupOmission
					marker.RunID = "another-run"
					invalid = marker
				}
				data, err := json.Marshal(struct {
					store.CapabilityRecord
					Marker any `json:"startup_omission"`
				}{record, invalid})
				if err != nil {
					t.Fatal(err)
				}
				engineSQL(t, f.store, `UPDATE capabilities SET authority_json=? WHERE prefix=?`, data, f.nodePrefix)
				handler := f.server.Handler()
				engineClaimHTTP(t, handler, f.nodeBearer, "GET", "/api/v1/runs/run/local-host/nodes/job-a", "", http.StatusOK)
				reply := doNodeSnapshotHTTP(t, handler, f.nodeBearer, "run", "job-a", f.identity)
				if reply.Code != http.StatusOK || reply.Header().Get(localhostwire.AcceptedOmittedHeader) != "" {
					t.Fatalf("expected a full snapshot, got status %d: %s", reply.Code, reply.Body.String())
				}
				snapshot := decodeNodeSnapshot(t, reply)
				if snapshot.Run.Spec == nil || len(snapshot.Run.Plan) == 0 {
					t.Fatal("full snapshot is missing accepted documents")
				}
			})
		}

		t.Run("revoked node credential clears the marker and refuses both reads", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			if record := readNodeAward(t, f); record.StartupOmission == nil || record.Value.RevokedAt != nil {
				t.Fatal("expected a live marked job award")
			}
			_, admin, err := teststore.ProvisionCredential(t.Context(), f.store, capability.ProvisionSpec{
				Kind: capability.ProvisionMember, Team: "a", AllowTeamAdmin: true,
				Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "revoker"},
				Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.TeamAdmin},
			})
			if err != nil {
				t.Fatal(err)
			}
			actor := runstate.Actor{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: admin.Prefix}}
			if err := f.tenant.RevokeAuthority(t.Context(), actor, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: f.nodePrefix}); err != nil {
				t.Fatal(err)
			}
			if record := readNodeAward(t, f); record.StartupOmission != nil || record.Value.RevokedAt == nil {
				t.Fatal("revocation did not clear the marker on the job award")
			}
			if status := assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity); status != http.StatusUnauthorized {
				t.Fatalf("revoked job award got status %d, want %d", status, http.StatusUnauthorized)
			}
		})

		t.Run("revoked ancestor refuses both reads on a still marked award", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			_, admin, err := teststore.ProvisionCredential(t.Context(), f.store, capability.ProvisionSpec{
				Kind:    capability.ProvisionBootstrap,
				Subject: capability.Subject{Kind: capability.SubjectOperator, ID: "revoker"},
				Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.OperatorTokens},
			})
			if err != nil {
				t.Fatal(err)
			}
			actor := runstate.Actor{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: admin.Prefix}}
			if err := f.store.AsOperator().RevokeAuthority(t.Context(), actor, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "launcher"}); err != nil {
				t.Fatal(err)
			}
			if record := readNodeAward(t, f); record.StartupOmission == nil || record.Value.RevokedAt != nil {
				t.Fatal("expected the leaf to remain marked and unrevoked after ancestor revocation")
			}
			if status := assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity); status != http.StatusUnauthorized {
				t.Fatalf("revoked ancestor got status %d, want %d", status, http.StatusUnauthorized)
			}
		})

		t.Run("terminal cancelled job refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			nowNS := f.now().UnixNano()
			engineSQL(t, f.store, `UPDATE nodes SET status='done',outcome='cancelled',claimed_by=NULL,lease_expires_at=NULL,capability_prefix='',cancel_requested_at=?,finished_at=? WHERE team='a' AND run_id='run' AND node_id='job-a'`, nowNS, nowNS)
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		})

		t.Run("terminal cancelled run refused identically", func(t *testing.T) {
			f := newNodeOmissionFixtureOn(t, open)
			nowNS := f.now().UnixNano()
			engineSQL(t, f.store, `UPDATE runs SET status='cancelled',cancel_requested_at=?,finished_at=? WHERE team='a' AND id='run'`, nowNS, nowNS)
			assertRefusedIdentically(t, f.server.Handler(), f.nodeBearer, "run", "job-a", f.identity)
		})
	})
}
