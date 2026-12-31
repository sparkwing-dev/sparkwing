package store

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func assertNoRunsDocumentBlobSelect(t *testing.T, queries []string) {
	t.Helper()
	sawRunsMetadata := false
	for _, q := range queries {
		if !strings.Contains(q, "FROM runs") {
			continue
		}
		if strings.Contains(q, "spec_json") || strings.Contains(q, "plan_json") {
			t.Fatalf("omitted fast-path ReadNodeStartup selected runs spec_json/plan_json: %s", q)
		}
		sawRunsMetadata = true
	}
	if !sawRunsMetadata {
		t.Fatalf("expected metadata-only runs SELECT in fast-path queries, got: %v", queries)
	}
}

func persistCapabilityWithOmission(t testing.TB, s *Store, c capability.Capability, omission *NodeStartupOmission) {
	t.Helper()
	tx, err := s.beginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOrLog(tx)
	if err := tx.operator.persistCapabilityTx(t.Context(), tx, c, nil, omission); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// perf+safety: proves ReadNodeStartup takes the metadata-only fast path (never selecting
// runs.spec_json or runs.plan_json) ONLY when the live direct node award carries a
// persisted server-only StartupOmission marker matching the held identity and live run columns.
func TestReadNodeStartupAwardBoundOmissionAndNoBlobRead(t *testing.T) {
	nowVal := time.Unix(1700000000, 0).UTC()
	now := &nowVal
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.clock = func() time.Time { return *now }
	t.Cleanup(func() { _ = s.Close() })
	rewriteSchemaExec(t, s.db, `INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1),('b',1,1)`)
	rewriteSchemaExec(t, s.db, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) VALUES ('a','run',1,'p','running',?,'request',1,'gh:1','host','execute','account',1,'r30',30)`, []byte(`{"version":1,"request":{"git":{"repository":{"key":"gh:1"}}},"provenance":{"trust":"asserted","pipeline":"p","writer":"account/fixture"}}`))
	rewriteSchemaExec(t, s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,claimed_by,capability_prefix,generation,attempt,started_at,lease_expires_at,expansion) VALUES ('a','run','job','running',?,?,'runner','claim',2,3,?,?,'expected')`, []byte(`{"id":"job"}`), []byte(`{}`), now.Add(-time.Minute).UnixNano(), now.Add(-time.Second).UnixNano())
	tenant, err := s.ForTeam(t.Context(), "a")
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
		Source:        runspec.Source{Ref: commit, Location: runspec.SourceLocation{RemoteURL: "https://example.com/acme/repo.git", PipelineDir: ".sparkwing"}},
		RequestedArgs: map[string]string{},
		SecretArgs:    runspec.Optional[[]string]{Set: true, Value: []string{}},
	}, runspec.IntakeFacts{
		RunID:      "run",
		AdmittedAt: *now,
		Provenance: assertedProvenance(t, "ci", "", commit),
	})
	if err != nil {
		t.Fatal(err)
	}
	reqBytes, err := json.Marshal(sealedReq)
	if err != nil {
		t.Fatal(err)
	}
	plan := nodewire.PlanDoc{
		Jobs: []nodewire.JobSpec{
			{ID: "job", Steps: []nodewire.StepSpec{{ID: "step"}}},
			{ID: "sibling", Steps: []nodewire.StepSpec{{ID: "step"}}},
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
	sealedSpec, err := runspec.SealSpec(runspec.SealInput{
		Request:      sealedReq,
		Declarations: declarations,
		Plan:         planBytes,
		Now:          *now,
		Resolved: runspec.Resolved{
			Engine: engineid.Identity{
				Version:        "v1.0.0",
				ManifestDigest: "manifest",
				Pin:            engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"},
			},
			Args:       map[string]string{},
			SecretArgs: []string{},
			Settings:   resolvedSettings,
			Guards:     runspec.Guards{Passed: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	specBytes, err := json.Marshal(sealedSpec)
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, tenant.s.db,
		`UPDATE runs SET request_json=?,request_hash=?,spec_json=?,spec_hash=?,plan_json=?,plan_hash=?,sealed_at=?,plan_accepted_generation=3,dispatch='controller',status='running' WHERE team='a' AND id='run'`,
		reqBytes, string(sealedReq.Hash), specBytes, string(sealedSpec.Hash), planBytes, string(sealedSpec.PlanHash), now.UnixNano())
	jobSpecBytes, err := json.Marshal(plan.Jobs[0])
	if err != nil {
		t.Fatal(err)
	}
	siblingSpecBytes, err := json.Marshal(plan.Jobs[1])
	if err != nil {
		t.Fatal(err)
	}
	nonAncReg, err := runspec.BuildSecretRegistration(runspec.Request{}, runspec.Resolved{
		SecretRegistration: runspec.SecretRegistration{
			Defaults: []runspec.SecretValue{{Raw: "sibling-mask-secret-99"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	nonAncRegBytes, err := json.Marshal(nonAncReg)
	if err != nil {
		t.Fatal(err)
	}
	nonAncBody := []byte(`{"jobs":[{"id":"gen-child","steps":[{"id":"s"}]}]}`)
	nonAncDigest, err := runspec.CanonicalHash(struct {
		Body         json.RawMessage
		Registration runspec.SecretRegistration
	}{nonAncBody, nonAncReg})
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, tenant.s.db,
		`UPDATE nodes SET status='pending',claimed_by='holder-1',capability_prefix='node-award',generation=2,attempt=0,lease_expires_at=?,spec_json=? WHERE team='a' AND run_id='run' AND node_id='job'`,
		now.Add(time.Hour).UnixNano(), jobSpecBytes)
	rewriteSchemaExec(t, tenant.s.db,
		`INSERT INTO nodes(team,run_id,node_id,status,outcome,finished_at,spec_json,execution_json,state_seq,generation,expansion_body,expansion_digest,expansion_registration) VALUES ('a','run','sibling','done','success',1,?,?,1,1,?,?,?)`,
		siblingSpecBytes, []byte(`{}`), nonAncBody, string(nonAncDigest), nonAncRegBytes)
	rewriteSchemaExec(t, tenant.s.db,
		`INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,claimed_by,capability_prefix,generation,lease_expires_at,needs_labels,prefers_labels,claimed_at) VALUES ('a','run','claimed','trigger',1,1,'owner-host','owner-award',5,?,?,?,1)`,
		now.Add(time.Hour).UnixNano(), []byte(`[]`), []byte(`[]`))

	runnerCap := authorityRoot("runner-root", "a")
	runnerCap.Grants = []capability.Grant{capability.NodesClaim}
	authorityPersist(t, tenant.s, runnerCap)
	runnerParent := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "runner-root"}

	nodeUnitID, err := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job"})
	if err != nil {
		t.Fatal(err)
	}
	matchingHeld := &AcceptedDocumentsIdentity{
		RunID:       "run",
		RequestHash: string(sealedReq.Hash),
		SpecHash:    string(sealedSpec.Hash),
		PlanHash:    string(sealedSpec.PlanHash),
		Generation:  3,
	}

	unmarkedCap := authorityRoot("node-unmarked", "a")
	unmarkedCap.Parent = &runnerParent
	unmarkedCap.Issuance = capability.Award
	unmarkedCap.Delivery = capability.DeliveryDirect
	unmarkedCap.Unit = capability.UnitNode
	unmarkedCap.UnitID = nodeUnitID
	unmarkedCap.Purpose = capability.PurposeWork
	unmarkedCap.Billing = &capability.BillingProvenance{PayerTeam: "a", ReservationID: "award:unmarked", ExecutorClass: "runner", Start: capability.BillingAtStart, Unit: capability.BillingJob}
	unmarkedCap.Grants = []capability.Grant{capability.DataRead}
	unmarkedCap.Binding = capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Generation: 2, Holder: "holder-1", Attempt: 0}
	authorityPersist(t, tenant.s, unmarkedCap)
	rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET capability_prefix='node-unmarked' WHERE team='a' AND run_id='run' AND node_id='job'`)

	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	res, err := tenant.ReadNodeStartup(t.Context(), capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "node-unmarked"}, ref, matchingHeld)
	if err != nil {
		t.Fatalf("unmarked ReadNodeStartup: %v", err)
	}
	if res.Omitted != nil || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
		t.Fatalf("unmarked award unexpectedly omitted: omitted=%+v spec=%v", res.Omitted, res.Snapshot.Run.Spec != nil)
	}

	nodeCap := authorityRoot("node-award", "a")
	nodeCap.Parent = &runnerParent
	nodeCap.Issuance = capability.Award
	nodeCap.Delivery = capability.DeliveryDirect
	nodeCap.Unit = capability.UnitNode
	nodeCap.UnitID = nodeUnitID
	nodeCap.Purpose = capability.PurposeWork
	nodeCap.Billing = &capability.BillingProvenance{PayerTeam: "a", ReservationID: "award:holder-1", ExecutorClass: "runner", Start: capability.BillingAtStart, Unit: capability.BillingJob}
	nodeCap.Grants = []capability.Grant{capability.DataRead}
	nodeCap.Binding = capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Generation: 2, Holder: "holder-1", Attempt: 0}
	persistCapabilityWithOmission(t, tenant.s, nodeCap, &NodeStartupOmission{
		Team:       "a",
		RunID:      "run",
		NodeID:     "job",
		Generation: 2,
		Attempt:    0,
		Identity:   *matchingHeld,
	})
	rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET capability_prefix='node-award' WHERE team='a' AND run_id='run' AND node_id='job'`)

	ownerCap := authorityRoot("owner-award", "a")
	ownerCap.Parent = &runnerParent
	ownerCap.Issuance = capability.Award
	ownerCap.Delivery = capability.DeliveryDirect
	ownerCap.Unit = capability.UnitTrigger
	ownerCap.UnitID = "run"
	ownerCap.Purpose = capability.PurposeTrigger
	ownerCap.Billing = &capability.BillingProvenance{PayerTeam: "a", ReservationID: "award:owner-host", ExecutorClass: "customer", Start: capability.BillingAtAward, Unit: capability.BillingHost}
	ownerCap.Grants = []capability.Grant{capability.DataRead}
	ownerCap.Binding = capability.Binding{Kind: capability.BindingTrigger, RunID: "run", Generation: 5, Holder: "owner-host"}
	authorityPersist(t, tenant.s, ownerCap)

	nodeAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "node-award"}
	ownerAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "owner-award"}

	counter := tenant.s.TestOnlyCountQueries(t)

	res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, nil)
	if err != nil {
		t.Fatalf("unhinted ReadNodeStartup: %v", err)
	}
	fullCount, _ := counter.TakeQueries()
	if res.Omitted != nil || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
		t.Fatalf("unhinted read unexpected result: omitted=%v spec=%v", res.Omitted, res.Snapshot.Run.Spec != nil)
	}
	if len(res.Snapshot.Expansions) != 1 || res.Snapshot.Expansions[0].Source.NodeID != "sibling" || !slices.Contains(res.Snapshot.Expansions[0].Registration.Values, "sibling-mask-secret-99") {
		t.Fatalf("unhinted read lost non-ancestor expansion masking registration: expansions=%+v", res.Snapshot.Expansions)
	}

	for _, tc := range []struct {
		name string
		held *AcceptedDocumentsIdentity
	}{
		{name: "empty held", held: &AcceptedDocumentsIdentity{}},
		{name: "wrong execution run", held: &AcceptedDocumentsIdentity{RunID: "source-run", RequestHash: matchingHeld.RequestHash, SpecHash: matchingHeld.SpecHash, PlanHash: matchingHeld.PlanHash, Generation: 3}},
		{name: "wrong request hash", held: &AcceptedDocumentsIdentity{RunID: "run", RequestHash: "wrong", SpecHash: matchingHeld.SpecHash, PlanHash: matchingHeld.PlanHash, Generation: 3}},
		{name: "wrong spec hash", held: &AcceptedDocumentsIdentity{RunID: "run", RequestHash: matchingHeld.RequestHash, SpecHash: "wrong", PlanHash: matchingHeld.PlanHash, Generation: 3}},
		{name: "wrong plan hash", held: &AcceptedDocumentsIdentity{RunID: "run", RequestHash: matchingHeld.RequestHash, SpecHash: matchingHeld.SpecHash, PlanHash: "wrong", Generation: 3}},
		{name: "wrong generation", held: &AcceptedDocumentsIdentity{RunID: "run", RequestHash: matchingHeld.RequestHash, SpecHash: matchingHeld.SpecHash, PlanHash: matchingHeld.PlanHash, Generation: 4}},
	} {
		res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, tc.held)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		counter.Take()
		if res.Omitted != nil || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
			t.Fatalf("%s unexpectedly omitted: omitted=%+v", tc.name, res.Omitted)
		}
	}

	res, err = tenant.ReadNodeStartup(t.Context(), ownerAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("owner ReadNodeStartup: %v", err)
	}
	counter.Take()
	if res.Omitted != nil || res.Snapshot.Run.Spec == nil {
		t.Fatalf("owner read unexpectedly omitted: omitted=%+v", res.Omitted)
	}

	res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("matching ReadNodeStartup: %v", err)
	}
	fastCount, fastQueries := counter.TakeQueries()
	if res.Omitted == nil || *res.Omitted != *matchingHeld || res.Snapshot.Run.Spec != nil || len(res.Snapshot.Run.Plan) != 0 {
		t.Fatalf("matching read unexpected result: omitted=%+v spec=%v", res.Omitted, res.Snapshot.Run.Spec != nil)
	}
	if len(res.Snapshot.Expansions) != 1 || res.Snapshot.Expansions[0].Source.NodeID != "sibling" || !slices.Contains(res.Snapshot.Expansions[0].Registration.Values, "sibling-mask-secret-99") {
		t.Fatalf("matching read lost non-ancestor expansion masking registration: %+v", res.Snapshot.Expansions)
	}
	assertNoRunsDocumentBlobSelect(t, fastQueries)
	if fastCount.Statements > fullCount.Statements {
		t.Fatalf("fast path used more statements (%d) than full path (%d)", fastCount.Statements, fullCount.Statements)
	}

	rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET cancel_requested_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, now.UnixNano())
	res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("cancelled node ReadNodeStartup: %v", err)
	}
	counter.Take()
	if res.Omitted != nil || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
		t.Fatalf("cancelled node unexpectedly omitted: omitted=%+v", res.Omitted)
	}
	rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET cancel_requested_at=NULL WHERE team='a' AND run_id='run' AND node_id='job'`)

	rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET cancel_requested_at=? WHERE team='a' AND id='run'`, now.UnixNano())
	res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("cancelled run ReadNodeStartup: %v", err)
	}
	counter.Take()
	if res.Omitted != nil || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
		t.Fatalf("cancelled run unexpectedly omitted: omitted=%+v", res.Omitted)
	}
	rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET cancel_requested_at=NULL WHERE team='a' AND id='run'`)

	rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET plan_accepted_generation=4 WHERE team='a' AND id='run'`)
	res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("changed generation ReadNodeStartup: %v", err)
	}
	counter.Take()
	if res.Omitted != nil || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
		t.Fatalf("changed generation unexpectedly omitted: omitted=%+v", res.Omitted)
	}
	rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET plan_accepted_generation=3 WHERE team='a' AND id='run'`)
}

// safety: proves CapabilityRecord.Validate rejects invalid StartupOmission bindings and
// that revoking or replacing awards never copies StartupOmission onto another credential.
func TestCapabilityRecordStartupOmissionValidationAndNonCopy(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	exp := now.Add(time.Hour)
	parent := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "runner-root"}
	unitID, err := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: "run-1", NodeID: "job-1"})
	if err != nil {
		t.Fatal(err)
	}
	validCap := capability.Capability{
		Prefix:        "node-award-1",
		Team:          "a",
		Subject:       capability.Subject{Kind: capability.SubjectMachine, ID: "runner-1"},
		Audience:      capability.Controller,
		Grants:        []capability.Grant{capability.DataRead},
		Issuance:      capability.Award,
		Unit:          capability.UnitNode,
		UnitID:        unitID,
		Purpose:       capability.PurposeWork,
		Delivery:      capability.DeliveryDirect,
		Parent:        &parent,
		Binding:       capability.Binding{Kind: capability.BindingNode, RunID: "run-1", NodeID: "job-1", Generation: 2, Holder: "runner-1", Attempt: 0},
		Billing:       &capability.BillingProvenance{PayerTeam: "a", ReservationID: "res-1", ExecutorClass: "runner", Start: capability.BillingAtStart, Unit: capability.BillingJob},
		IssuedAt:      now,
		ExpiresAt:     &exp,
		ReservedPools: []string{},
		Repositories:  []string{},
	}
	validOmission := NodeStartupOmission{
		Team:       "a",
		RunID:      "run-1",
		NodeID:     "job-1",
		Generation: 2,
		Attempt:    0,
		Identity: AcceptedDocumentsIdentity{
			RunID:       "run-1",
			RequestHash: "req-hash",
			SpecHash:    "spec-hash",
			PlanHash:    "plan-hash",
			Generation:  1,
		},
	}
	if err := (CapabilityRecord{Version: 1, Value: validCap, StartupOmission: &validOmission}).Validate(); err != nil {
		t.Fatalf("valid StartupOmission rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*capability.Capability, *NodeStartupOmission)
	}{
		{"bootstrap delivery", func(c *capability.Capability, _ *NodeStartupOmission) { c.Delivery = capability.DeliveryBootstrap }},
		{"delegate issuance", func(c *capability.Capability, _ *NodeStartupOmission) { c.Issuance = capability.Delegate }},
		{"mismatched team", func(_ *capability.Capability, o *NodeStartupOmission) { o.Team = "b" }},
		{"mismatched run", func(_ *capability.Capability, o *NodeStartupOmission) { o.RunID = "run-2"; o.Identity.RunID = "run-2" }},
		{"mismatched identity run", func(_ *capability.Capability, o *NodeStartupOmission) { o.Identity.RunID = "run-2" }},
		{"mismatched node", func(_ *capability.Capability, o *NodeStartupOmission) { o.NodeID = "job-2" }},
		{"mismatched generation", func(_ *capability.Capability, o *NodeStartupOmission) { o.Generation = 3 }},
		{"mismatched attempt", func(_ *capability.Capability, o *NodeStartupOmission) { o.Attempt = 1 }},
		{"zero accepted generation", func(_ *capability.Capability, o *NodeStartupOmission) { o.Identity.Generation = 0 }},
		{"empty spec hash", func(_ *capability.Capability, o *NodeStartupOmission) { o.Identity.SpecHash = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validCap
			o := validOmission
			tc.mutate(&c, &o)
			if err := (CapabilityRecord{Version: 1, Value: c, StartupOmission: &o}).Validate(); err == nil {
				t.Fatalf("case %q unexpectedly passed CapabilityRecord.Validate", tc.name)
			}
		})
	}
}

// safety: proves the trusted writer and rotation invariants directly at the store layer:
//   - positive plan_accepted_generation on legacy rows never produces StartupOmission;
//   - plaintext cases that RotateSealedValues would envelope (public RequestedArgs,
//     public declaration default, public job argument default) never produce StartupOmission
//     even on a keyless store;
//   - actual stored plan_json argument envelope with a public default never produces StartupOmission;
//   - real RotateSealedValues preserves decoded Request/Spec/Plan/masks and keeps eligible runs
//     eligible and protected/enveloped runs returning full replies;
//   - direct ClaimUnit writes StartupOmission in the single INSERT INTO capabilities with zero
//     extra UPDATE capabilities statements.
func TestNodeStartupOmissionWriterAuditAndKeyRotation(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	key1 := bytes.Repeat([]byte{11}, secrets.KeySize)
	key2 := bytes.Repeat([]byte{22}, secrets.KeySize)
	cipher1, err := secrets.NewCipher(key1)
	if err != nil {
		t.Fatal(err)
	}
	cipher2, err := secrets.NewCipherWithPrevious(key2, key1)
	if err != nil {
		t.Fatal(err)
	}
	pubDefault := "public-default-val"
	commit := "0123456789abcdef0123456789abcdef01234567"

	seedRunAndEvaluate := func(t *testing.T, s *Store, team Team, runID string, req runspec.Request, resolved runspec.Resolved, planDoc nodewire.PlanDoc, mutateSQL func(*Store)) (*NodeStartupOmission, runspec.SealedRequest, runspec.Spec, []byte) {
		t.Helper()
		sealedReq, err := runspec.SealRequest(req, runspec.IntakeFacts{
			RunID:      runID,
			AdmittedAt: now,
			Provenance: assertedProvenance(t, req.Pipeline, "", commit),
		})
		if err != nil {
			t.Fatal(err)
		}
		planBytes, err := json.Marshal(planDoc)
		if err != nil {
			t.Fatal(err)
		}
		decls := runspec.CheckoutDeclarations{Version: 1}
		resolvedSettings, err := settings.ResolvePlan(settings.PlanInputs{
			Request:      sealedReq,
			Declarations: decls,
			Plan:         planDoc,
		})
		if err != nil {
			t.Fatal(err)
		}
		resolved.Engine = engineid.Identity{
			Version:        "v1.0.0",
			ManifestDigest: "manifest",
			Pin:            engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"},
		}
		resolved.Settings = resolvedSettings
		resolved.Guards = runspec.Guards{Passed: true}
		sealedSpec, err := runspec.SealSpec(runspec.SealInput{
			Request:      sealedReq,
			Declarations: decls,
			Plan:         planBytes,
			Now:          now,
			Resolved:     resolved,
		})
		if err != nil {
			t.Fatal(err)
		}
		encodedReq, err := encodeRunRequest(s, team, runID, sealedReq)
		if err != nil {
			t.Fatal(err)
		}
		encodedSpec, err := encodeRunSpec(s, team, runID, sealedSpec)
		if err != nil {
			t.Fatal(err)
		}
		encodedPlan, err := encodeJobArgumentBody(s, team, runID, planArgumentsScope, planBytes)
		if err != nil {
			t.Fatal(err)
		}
		rewriteSchemaExec(t, s.db,
			`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,spec_json,spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) VALUES (?,?,(SELECT COALESCE(MAX(number),0)+1 FROM runs WHERE team=?),'ci','running',?,?,?,?,?,?,?,?,1,'gh:1','controller','execute','tester',?,'standard',30)`,
			team, runID, team, encodedReq, string(sealedReq.Hash), now.UnixNano(), encodedSpec, string(sealedSpec.Hash), now.UnixNano(), encodedPlan, string(sealedSpec.PlanHash), now.UnixNano())
		if mutateSQL != nil {
			mutateSQL(s)
		}
		unitID, err := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(runID), NodeID: "job"})
		if err != nil {
			t.Fatal(err)
		}
		parent := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "runner-root"}
		exp := now.Add(time.Hour)
		c := capability.Capability{
			Prefix:        "award-" + runID,
			Team:          string(team),
			Subject:       capability.Subject{Kind: capability.SubjectMachine, ID: "runner-1"},
			Audience:      capability.Controller,
			Grants:        []capability.Grant{capability.DataRead},
			Issuance:      capability.Award,
			Unit:          capability.UnitNode,
			UnitID:        unitID,
			Purpose:       capability.PurposeWork,
			Delivery:      capability.DeliveryDirect,
			Parent:        &parent,
			Binding:       capability.Binding{Kind: capability.BindingNode, RunID: runID, NodeID: "job", Generation: 1, Holder: "runner-1", Attempt: 0},
			Billing:       &capability.BillingProvenance{PayerTeam: string(team), ReservationID: "res-" + runID, ExecutorClass: "runner", Start: capability.BillingAtStart, Unit: capability.BillingJob},
			IssuedAt:      now,
			ExpiresAt:     &exp,
			ReservedPools: []string{},
			Repositories:  []string{},
		}
		tx, err := s.beginSnapshotReadTx(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer rollbackOrLog(tx)
		omission, err := evaluateNodeStartupOmissionTx(t.Context(), tx, c)
		if err != nil {
			t.Fatalf("evaluateNodeStartupOmissionTx(%s): %v", runID, err)
		}
		return omission, sealedReq, sealedSpec, planBytes
	}

	baseReq := func() runspec.Request {
		return runspec.Request{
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
		}
	}
	basePlan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job", Steps: []nodewire.StepSpec{{ID: "step"}}}}}

	t.Run("keyless plaintext representation excludes rotation-envelopable cases and legacy positive generation", func(t *testing.T) {
		tenant, _, _ := stateFixture(t)
		tenant.s.runEnvCipher = nil
		eligible, _, _, _ := seedRunAndEvaluate(t, tenant.s, "a", "run-eligible", baseReq(), runspec.Resolved{Args: map[string]string{}, SecretArgs: []string{}}, basePlan, nil)
		if eligible == nil || eligible.RunID != "run-eligible" || eligible.Identity.RunID != "run-eligible" {
			t.Fatalf("eligible run got nil/wrong omission: %+v", eligible)
		}

		reqPublicArg := baseReq()
		reqPublicArg.RequestedArgs = map[string]string{"env": "staging"}
		if got, _, _, _ := seedRunAndEvaluate(t, tenant.s, "a", "run-plain-req-arg", reqPublicArg, runspec.Resolved{Args: map[string]string{"env": "staging"}, SecretArgs: []string{}}, basePlan, nil); got != nil {
			t.Fatalf("plaintext public RequestedArgs must be ineligible, got %+v", got)
		}

		if got, _, _, _ := seedRunAndEvaluate(t, tenant.s, "a", "run-plain-decl-def", baseReq(), runspec.Resolved{
			Args:                 map[string]string{},
			SecretArgs:           []string{},
			ArgumentDeclarations: []nodewire.ArgumentDescription{{Name: "mode", Type: "string", Default: &pubDefault}},
		}, basePlan, nil); got != nil {
			t.Fatalf("plaintext public declaration default must be ineligible, got %+v", got)
		}

		planPubDefault := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{
			ID:        "job",
			Steps:     []nodewire.StepSpec{{ID: "step"}},
			Arguments: []nodewire.ArgumentDescription{{Name: "mode", Type: "string", Default: &pubDefault}},
		}}}
		if got, _, _, _ := seedRunAndEvaluate(t, tenant.s, "a", "run-plain-plan-def", baseReq(), runspec.Resolved{Args: map[string]string{}, SecretArgs: []string{}}, planPubDefault, nil); got != nil {
			t.Fatalf("plaintext public job default in plan_json must be ineligible, got %+v", got)
		}

		if got, _, _, _ := seedRunAndEvaluate(t, tenant.s, "a", "run-legacy-v0", baseReq(), runspec.Resolved{Args: map[string]string{}, SecretArgs: []string{}}, basePlan, func(s *Store) {
			var specJSON string
			if err := s.db.QueryRowContext(t.Context(), `SELECT spec_json FROM runs WHERE team='a' AND id='run-legacy-v0'`).Scan(&specJSON); err != nil {
				t.Fatal(err)
			}
			legacy := strings.Replace(specJSON, `"secret_registration":{"version":1`, `"secret_registration":{"version":0`, 1)
			if legacy == specJSON {
				t.Fatal("failed to craft legacy v0 spec")
			}
			rewriteSchemaExec(t, s.db, `UPDATE runs SET spec_json=? WHERE team='a' AND id='run-legacy-v0'`, []byte(legacy))
		}); got != nil {
			t.Fatalf("positive-generation legacy v0 row must be ineligible, got %+v", got)
		}
	})

	t.Run("encrypted store actual plan envelope with public default and real key rotation", func(t *testing.T) {
		tenant, _, _ := stateFixture(t)
		tenant.s.runEnvCipher = cipher1
		eligBefore, eligReq, eligSpec, eligPlan := seedRunAndEvaluate(t, tenant.s, "a", "rot-elig", baseReq(), runspec.Resolved{Args: map[string]string{}, SecretArgs: []string{}}, basePlan, nil)
		if eligBefore == nil {
			t.Fatal("eligible run on encrypted store was not eligible before rotation")
		}

		planPubDefault := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{
			ID:        "job",
			Steps:     []nodewire.StepSpec{{ID: "step"}},
			Arguments: []nodewire.ArgumentDescription{{Name: "mode", Type: "string", Default: &pubDefault}},
		}}}
		pubEnvBefore, pubReq, pubSpec, pubPlan := seedRunAndEvaluate(t, tenant.s, "a", "rot-pub-plan-env", baseReq(), runspec.Resolved{Args: map[string]string{}, SecretArgs: []string{}}, planPubDefault, nil)
		if pubEnvBefore != nil {
			t.Fatalf("stored plan_json envelope with public default must be ineligible, got %+v", pubEnvBefore)
		}
		var rawPlanBefore []byte
		if err := tenant.s.db.QueryRowContext(t.Context(), `SELECT plan_json FROM runs WHERE team='a' AND id='rot-pub-plan-env'`).Scan(&rawPlanBefore); err != nil {
			t.Fatal(err)
		}
		if env, err := bodyArgumentsEnvelope(rawPlanBefore); err != nil || env == "" {
			t.Fatalf("expected actual stored argument_document_version envelope in plan_json, got env=%q err=%v raw=%s", env, err, string(rawPlanBefore))
		}

		protReqIn := baseReq()
		protReqIn.RequestedArgs = map[string]string{"tok": "secret-val-123"}
		protReqIn.SecretArgs = runspec.Optional[[]string]{Set: true, Value: []string{"tok"}}
		protBefore, protReq, protSpec, protPlan := seedRunAndEvaluate(t, tenant.s, "a", "rot-prot", protReqIn, runspec.Resolved{
			Args:                 map[string]string{"tok": "secret-val-123"},
			SecretArgs:           []string{"tok"},
			ArgumentDeclarations: []nodewire.ArgumentDescription{{Name: "tok", Type: "string", Secret: true}},
		}, basePlan, nil)
		if protBefore != nil {
			t.Fatalf("protected run must be ineligible, got %+v", protBefore)
		}

		plainBefore, plainReq, plainSpec, plainPlan := seedRunAndEvaluate(t, tenant.s, "a", "rot-plain-plan-def", baseReq(), runspec.Resolved{Args: map[string]string{}, SecretArgs: []string{}}, planPubDefault, func(s *Store) {
			rawPlain, err := json.Marshal(planPubDefault)
			if err != nil {
				t.Fatal(err)
			}
			rewriteSchemaExec(t, s.db, `UPDATE runs SET plan_json=? WHERE team='a' AND id='rot-plain-plan-def'`, rawPlain)
		})
		if plainBefore != nil {
			t.Fatalf("pre-sealing plaintext public-default plan must be ineligible before rotation, got %+v", plainBefore)
		}

		tenant.s.runEnvCipher = cipher2
		if err := tenant.s.inTx(t.Context(), func(tx *storeTx) error {
			r := &sealedRotationTx{tx: tx, cipher: cipher2}
			after := ""
			for {
				var more bool
				var err error
				after, more, err = r.runArguments(t.Context(), "a", after)
				if err != nil {
					return err
				}
				if !more {
					return nil
				}
			}
		}); err != nil {
			t.Fatalf("runArguments rotation: %v", err)
		}

		var rawPlanAfter, rawPlainAfter []byte
		if err := tenant.s.db.QueryRowContext(t.Context(), `SELECT plan_json FROM runs WHERE team='a' AND id='rot-pub-plan-env'`).Scan(&rawPlanAfter); err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(rawPlanBefore, rawPlanAfter) {
			t.Fatal("expected RotateSealedValues to rewrite rot-pub-plan-env plan_json bytes under new key")
		}
		if err := tenant.s.db.QueryRowContext(t.Context(), `SELECT plan_json FROM runs WHERE team='a' AND id='rot-plain-plan-def'`).Scan(&rawPlainAfter); err != nil {
			t.Fatal(err)
		}
		if env, err := bodyArgumentsEnvelope(rawPlainAfter); err != nil || env == "" {
			t.Fatalf("expected rotation to envelope rot-plain-plan-def plan_json, got env=%q err=%v", env, err)
		}

		type checkCase struct {
			id       string
			wantElig bool
			wantReq  runspec.SealedRequest
			wantSpec runspec.Spec
			wantPlan []byte
		}
		for _, tc := range []checkCase{
			{"rot-elig", true, eligReq, eligSpec, eligPlan},
			{"rot-pub-plan-env", false, pubReq, pubSpec, pubPlan},
			{"rot-prot", false, protReq, protSpec, protPlan},
			{"rot-plain-plan-def", false, plainReq, plainSpec, plainPlan},
		} {
			tx, err := tenant.s.beginSnapshotReadTx(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			row, err := readNodeStartupRunFullTx(t.Context(), tx, "a", tc.id)
			if err != nil {
				rollbackOrLog(tx)
				t.Fatalf("readNodeStartupRunFullTx(%s) after rotation: %v", tc.id, err)
			}
			if !reflect.DeepEqual(row.Request, tc.wantReq) {
				rollbackOrLog(tx)
				t.Fatalf("%s decoded Request changed after rotation", tc.id)
			}
			if row.Spec == nil || !reflect.DeepEqual(*row.Spec, tc.wantSpec) {
				rollbackOrLog(tx)
				t.Fatalf("%s decoded Spec/masks changed after rotation", tc.id)
			}
			if !bytes.Equal(row.Plan, tc.wantPlan) {
				rollbackOrLog(tx)
				t.Fatalf("%s decoded Plan changed after rotation", tc.id)
			}
			unitID, _ := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: runspec.RunID(tc.id), NodeID: "job"})
			parent := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: "runner-root"}
			exp := now.Add(time.Hour)
			got, err := evaluateNodeStartupOmissionTx(t.Context(), tx, capability.Capability{
				Prefix:        "post-rot-" + tc.id,
				Team:          "a",
				Subject:       capability.Subject{Kind: capability.SubjectMachine, ID: "runner-1"},
				Audience:      capability.Controller,
				Grants:        []capability.Grant{capability.DataRead},
				Issuance:      capability.Award,
				Unit:          capability.UnitNode,
				UnitID:        unitID,
				Purpose:       capability.PurposeWork,
				Delivery:      capability.DeliveryDirect,
				Parent:        &parent,
				Binding:       capability.Binding{Kind: capability.BindingNode, RunID: tc.id, NodeID: "job", Generation: 1, Holder: "runner-1", Attempt: 0},
				Billing:       &capability.BillingProvenance{PayerTeam: "a", ReservationID: "res-" + tc.id, ExecutorClass: "runner", Start: capability.BillingAtStart, Unit: capability.BillingJob},
				IssuedAt:      now,
				ExpiresAt:     &exp,
				ReservedPools: []string{},
				Repositories:  []string{},
			})
			rollbackOrLog(tx)
			if err != nil {
				t.Fatalf("evaluateNodeStartupOmissionTx(%s) after rotation: %v", tc.id, err)
			}
			if (got != nil) != tc.wantElig {
				t.Fatalf("%s eligibility after rotation = %v, want %v", tc.id, got != nil, tc.wantElig)
			}
		}
	})
}

// perf: proves direct UnitNode issuance persists StartupOmission inside the single
// INSERT INTO capabilities statement with zero additional capability UPDATE round trips.
func TestDirectNodeAwardPersistsStartupOmissionInSingleInsert(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.clock = func() time.Time { return now }
	t.Cleanup(func() { _ = s.Close() })

	commit := "0123456789abcdef0123456789abcdef01234567"
	rewriteSchemaExec(t, s.db, `INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1)`)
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
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job", Steps: []nodewire.StepSpec{{ID: "s"}}}}}
	planBytes, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	decls := runspec.CheckoutDeclarations{Version: 1}
	resolvedSettings, err := settings.ResolvePlan(settings.PlanInputs{Request: sealedReq, Declarations: decls, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	sealedSpec, err := runspec.SealSpec(runspec.SealInput{
		Request:      sealedReq,
		Declarations: decls,
		Plan:         planBytes,
		Now:          now,
		Resolved: runspec.Resolved{
			Engine:     engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}},
			Args:       map[string]string{},
			SecretArgs: []string{},
			Settings:   resolvedSettings,
			Guards:     runspec.Guards{Passed: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reqBytes, _ := json.Marshal(sealedReq)
	specBytes, _ := json.Marshal(sealedSpec)
	jobSpecBytes, _ := json.Marshal(plan.Jobs[0])
	jobSpecHash, _ := runspec.CanonicalHash(plan.Jobs[0])
	execBytes, _ := json.Marshal(resolvedSettings.Jobs["job"])
	rewriteSchemaExec(t, s.db,
		`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,spec_json,spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) VALUES ('a','run',1,'ci','running',?,?,?,?,?,?,?,?,2,'gh:1','controller','execute','tester',?,'standard',30)`,
		reqBytes, string(sealedReq.Hash), now.UnixNano(), specBytes, string(sealedSpec.Hash), now.UnixNano(), planBytes, string(sealedSpec.PlanHash), now.UnixNano())
	rewriteSchemaExec(t, s.db,
		`INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,finished_at,expires_at,needs_labels,prefers_labels) VALUES ('a','run','done','plan',1,1,1,?,?,?)`,
		now.Add(time.Hour).UnixNano(), []byte(`[]`), []byte(`[]`))
	rewriteSchemaExec(t, s.db,
		`INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,spec_hash,execution_json,state_seq,generation) VALUES ('a','run','job','pending',1,?,?,?,0,0)`,
		jobSpecBytes, string(jobSpecHash), execBytes)

	runnerCap := authorityRoot("runner-root", "a")
	runnerCap.Grants = []capability.Grant{capability.NodesClaim}
	authorityPersist(t, s, runnerCap)

	counter := s.TestOnlyCountQueries(t)
	claim, err := s.AsOperator().ClaimUnit(t.Context(), UnitDemand{
		CapabilityPrefix: "runner-root",
		Target:           &UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job"},
	})
	if err != nil {
		t.Fatalf("ClaimUnit: %v", err)
	}
	_, queries := counter.TakeQueries()
	capInserts := 0
	for _, q := range queries {
		if strings.HasPrefix(q, "INSERT INTO capabilities ") {
			capInserts++
		}
		if strings.HasPrefix(q, "UPDATE capabilities SET authority_json") {
			t.Fatalf("ClaimUnit performed extra UPDATE capabilities authority_json round trip: %s", q)
		}
	}
	if capInserts != 1 {
		t.Fatalf("expected 1 INSERT INTO capabilities, got %d", capInserts)
	}

	tx, err := s.beginSnapshotReadTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	record, err := tx.operator.loadCapabilityRecordTx(t.Context(), tx, claim.Award.CapabilityPrefix)
	rollbackOrLog(tx)
	if err != nil {
		t.Fatalf("loadCapabilityRecordTx: %v", err)
	}
	if record.StartupOmission == nil || record.StartupOmission.RunID != "run" || record.StartupOmission.NodeID != "job" || record.StartupOmission.Identity.Generation != 2 {
		t.Fatalf("persisted award missing expected StartupOmission: %+v", record.StartupOmission)
	}

	tenant, err := s.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	counter.Take()
	res, err := tenant.ReadNodeStartup(t.Context(), capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix}, runspec.NodeRef{RunID: "run", NodeID: "job"}, &record.StartupOmission.Identity)
	if err != nil {
		t.Fatalf("ReadNodeStartup after ClaimUnit: %v", err)
	}
	_, readQueries := counter.TakeQueries()
	if res.Omitted == nil || *res.Omitted != record.StartupOmission.Identity || res.Snapshot.Run.Spec != nil || len(res.Snapshot.Run.Plan) != 0 {
		t.Fatalf("ReadNodeStartup did not omit: omitted=%+v spec=%v", res.Omitted, res.Snapshot.Run.Spec != nil)
	}
	assertNoRunsDocumentBlobSelect(t, readQueries)
}

// safety: exercises ReadNodeStartup against every GET /local-host/nodes/{job}/snapshot route rule
// (direct/delegated node with effective attempt and live prefix, plan, Here, eval, revocation, fallback).
func TestReadNodeStartupRoutePolicyAuthorizationParity(t *testing.T) {
	nowVal := time.Unix(1700000000, 0).UTC()
	now := &nowVal
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.clock = func() time.Time { return *now }
	t.Cleanup(func() { _ = s.Close() })
	rewriteSchemaExec(t, s.db, `INSERT INTO teams(name,created_at,updated_at) VALUES ('a',1,1)`)

	tenant, err := s.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}

	commit := strings.Repeat("d", 40)
	sealedReq, err := runspec.SealRequest(runspec.Request{
		Version:       1,
		Team:          "a",
		Pipeline:      "ci",
		Mode:          runspec.IntakeExecute,
		Dispatch:      runspec.DispatchController,
		Origin:        runspec.OriginTrigger,
		Git:           runspec.Git{Repository: runspec.Repository{Key: "gh:1"}, SHA: commit},
		Source:        runspec.Source{Ref: commit, Location: runspec.SourceLocation{RemoteURL: "https://example.com/acme/repo.git", PipelineDir: ".sparkwing"}},
		RequestedArgs: map[string]string{},
		SecretArgs:    runspec.Optional[[]string]{Set: true, Value: []string{}},
	}, runspec.IntakeFacts{
		RunID:      "run",
		AdmittedAt: *now,
		Provenance: assertedProvenance(t, "ci", "", commit),
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := nodewire.PlanDoc{
		Jobs: []nodewire.JobSpec{
			{ID: "job", Steps: []nodewire.StepSpec{{ID: "step"}}},
			{ID: "source", Steps: []nodewire.StepSpec{{ID: "step"}}},
		},
	}
	planBytes, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	decls := runspec.CheckoutDeclarations{Version: 1}
	resolvedSettings, err := settings.ResolvePlan(settings.PlanInputs{Request: sealedReq, Declarations: decls, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	sealedSpec, err := runspec.SealSpec(runspec.SealInput{
		Request:      sealedReq,
		Declarations: decls,
		Plan:         planBytes,
		Now:          *now,
		Resolved: runspec.Resolved{
			Engine:     engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}},
			Args:       map[string]string{},
			SecretArgs: []string{},
			Settings:   resolvedSettings,
			Guards:     runspec.Guards{Passed: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reqBytes, _ := json.Marshal(sealedReq)
	specBytes, _ := json.Marshal(sealedSpec)
	jobSpecBytes, _ := json.Marshal(plan.Jobs[0])
	jobSpecHash, _ := runspec.CanonicalHash(plan.Jobs[0])
	sourceSpecBytes, _ := json.Marshal(plan.Jobs[1])
	sourceSpecHash, _ := runspec.CanonicalHash(plan.Jobs[1])
	execBytes, _ := json.Marshal(resolvedSettings.Jobs["job"])
	sourceExecBytes, _ := json.Marshal(resolvedSettings.Jobs["source"])

	leaseExp := now.Add(time.Hour).UnixNano()
	rewriteSchemaExec(t, s.db,
		`INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,spec_json,spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days) VALUES ('a','run',1,'ci','running',?,?,?,?,?,?,?,?,3,'gh:1','controller','execute','tester',?,'standard',30)`,
		reqBytes, string(sealedReq.Hash), now.UnixNano(), specBytes, string(sealedSpec.Hash), now.UnixNano(), planBytes, string(sealedSpec.PlanHash), now.UnixNano())
	rewriteSchemaExec(t, s.db,
		`INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,expires_at,claimed_by,capability_prefix,generation,claimed_at,lease_expires_at,needs_labels,prefers_labels) VALUES ('a','run','claimed','plan',1,1,?,'plan-host','plan-award',5,1,?,?,?)`,
		leaseExp, leaseExp, []byte(`[]`), []byte(`[]`))
	rewriteSchemaExec(t, s.db,
		`INSERT INTO nodes(team,run_id,node_id,status,ready_at,started_at,spec_json,spec_hash,execution_json,state_seq,claimed_by,capability_prefix,generation,attempt,lease_expires_at) VALUES ('a','run','job','running',1,1,?,?,?,1,'holder-1','node-award',2,1,?)`,
		jobSpecBytes, string(jobSpecHash), execBytes, leaseExp)
	rewriteSchemaExec(t, s.db,
		`INSERT INTO nodes(team,run_id,node_id,status,outcome,ready_at,started_at,finished_at,spec_json,spec_hash,execution_json,state_seq,claimed_by,capability_prefix,generation,attempt,lease_expires_at) VALUES ('a','run','source','done','success',1,1,2,?,?,?,2,NULL,'',4,1,NULL)`,
		sourceSpecBytes, string(sourceSpecHash), sourceExecBytes)
	rewriteSchemaExec(t, s.db,
		`INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at,finished_at,outcome) VALUES ('a','run','source',1,4,'src-host','src-award','runner','runner','remote',1,2,'success')`)
	rewriteSchemaExec(t, s.db,
		`INSERT INTO eval_units(team,run_id,source_node_id,source_generation,status,generation,claimed_by,capability_prefix,lease_expires_at,claimed_at,started_at) VALUES ('a','run','source',4,'running',8,'eval-host','eval-award',?,1,1)`,
		leaseExp)

	rootCap := authorityRoot("runner-root", "a")
	rootCap.Grants = []capability.Grant{capability.NodesClaim, capability.TriggersClaim, capability.RunsWrite}
	authorityPersist(t, s, rootCap)
	rootParent := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: rootCap.Prefix}

	nodeUnitID, err := encodeAwardUnit(UnitRef{Kind: capability.UnitNode, RunID: "run", NodeID: "job"})
	if err != nil {
		t.Fatal(err)
	}
	evalUnitID, err := encodeAwardUnit(UnitRef{Kind: capability.UnitEval, RunID: "run", NodeID: "source", SourceGeneration: 4})
	if err != nil {
		t.Fatal(err)
	}

	matchingHeld := &AcceptedDocumentsIdentity{
		RunID:       "run",
		RequestHash: string(sealedReq.Hash),
		SpecHash:    string(sealedSpec.Hash),
		PlanHash:    string(sealedSpec.PlanHash),
		Generation:  3,
	}

	nodeCap := authorityRoot("node-award", "a")
	nodeCap.Parent = &rootParent
	nodeCap.Issuance = capability.Award
	nodeCap.Delivery = capability.DeliveryDirect
	nodeCap.Unit = capability.UnitNode
	nodeCap.UnitID = nodeUnitID
	nodeCap.Purpose = capability.PurposeWork
	nodeCap.Billing = &capability.BillingProvenance{PayerTeam: "a", ReservationID: "award:node", ExecutorClass: "runner", Start: capability.BillingAtStart, Unit: capability.BillingJob}
	nodeCap.Grants = []capability.Grant{capability.DataRead}
	nodeCap.Binding = capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Generation: 2, Holder: "holder-1", Attempt: 0}
	persistCapabilityWithOmission(t, s, nodeCap, &NodeStartupOmission{
		Team:       "a",
		RunID:      "run",
		NodeID:     "job",
		Generation: 2,
		Attempt:    0,
		Identity:   *matchingHeld,
	})

	nodeParent := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: nodeCap.Prefix}
	delegatedCap := authorityRoot("node-delegated", "a")
	delegatedCap.Parent = &nodeParent
	delegatedCap.Issuance = capability.Delegate
	delegatedCap.Delivery = capability.DeliveryDirect
	delegatedCap.Unit = capability.UnitNode
	delegatedCap.UnitID = nodeUnitID
	delegatedCap.Purpose = capability.PurposeWork
	delegatedCap.Billing = nodeCap.Billing
	delegatedCap.Grants = []capability.Grant{capability.DataRead}
	delegatedCap.Binding = nodeCap.Binding
	authorityPersist(t, s, delegatedCap)

	wrongAttemptCap := authorityRoot("node-wrong-attempt", "a")
	wrongAttemptCap.Parent = &rootParent
	wrongAttemptCap.Issuance = capability.Award
	wrongAttemptCap.Delivery = capability.DeliveryDirect
	wrongAttemptCap.Unit = capability.UnitNode
	wrongAttemptCap.UnitID = nodeUnitID
	wrongAttemptCap.Purpose = capability.PurposeWork
	wrongAttemptCap.Billing = nodeCap.Billing
	wrongAttemptCap.Grants = []capability.Grant{capability.DataRead}
	wrongAttemptCap.Binding = capability.Binding{Kind: capability.BindingNode, RunID: "run", NodeID: "job", Generation: 2, Holder: "holder-1", Attempt: 2}
	authorityPersist(t, s, wrongAttemptCap)

	planCap := authorityRoot("plan-award", "a")
	planCap.Parent = &rootParent
	planCap.Issuance = capability.Award
	planCap.Delivery = capability.DeliveryDirect
	planCap.Unit = capability.UnitPlan
	planCap.UnitID = "run"
	planCap.Purpose = capability.PurposePlan
	planCap.Billing = &capability.BillingProvenance{PayerTeam: "a", ReservationID: "award:plan", ExecutorClass: "runner", Start: capability.BillingAtAward, Unit: capability.BillingPlan}
	planCap.Grants = []capability.Grant{capability.DataRead}
	planCap.Binding = capability.Binding{Kind: capability.BindingRun, RunID: "run", Generation: 5, Holder: "plan-host"}
	authorityPersist(t, s, planCap)

	hereCap := authorityRoot("here-award", "a")
	hereCap.Parent = &rootParent
	hereCap.Issuance = capability.Award
	hereCap.Delivery = capability.DeliveryDirect
	hereCap.Unit = capability.UnitTrigger
	hereCap.UnitID = "run"
	hereCap.Purpose = capability.PurposeHere
	hereCap.Billing = &capability.BillingProvenance{PayerTeam: "a", ReservationID: "award:here", ExecutorClass: "customer", Start: capability.BillingAtAward, Unit: capability.BillingHost}
	hereCap.Grants = []capability.Grant{capability.DataRead}
	hereCap.Binding = capability.Binding{Kind: capability.BindingTrigger, RunID: "run", Generation: 0, Reservation: "here:run"}
	authorityPersist(t, s, hereCap)

	evalCap := authorityRoot("eval-award", "a")
	evalCap.Parent = &rootParent
	evalCap.Issuance = capability.Award
	evalCap.Delivery = capability.DeliveryDirect
	evalCap.Unit = capability.UnitEval
	evalCap.UnitID = evalUnitID
	evalCap.Purpose = capability.PurposeEval
	evalCap.Billing = &capability.BillingProvenance{PayerTeam: "a", ReservationID: "award:eval", ExecutorClass: "runner", Start: capability.BillingAtAward, Unit: capability.BillingEval}
	evalCap.Grants = []capability.Grant{capability.ExpansionSubmit}
	evalCap.Binding = capability.Binding{
		Kind:       capability.BindingNode,
		RunID:      "run",
		NodeID:     "source",
		Generation: 4,
		Expansion:  &capability.LeaseRef{Kind: capability.UnitEval, ID: evalUnitID, Holder: "eval-host", Generation: 8},
	}
	authorityPersist(t, s, evalCap)

	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	nodeAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: nodeCap.Prefix}
	delegatedAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: delegatedCap.Prefix}
	wrongAttemptAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: wrongAttemptCap.Prefix}
	planAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: planCap.Prefix}
	hereAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: hereCap.Prefix}
	evalAuth := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: evalCap.Prefix}

	counter := s.TestOnlyCountQueries(t)

	res, err := tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("started zero-bound node award failed: %v", err)
	}
	_, queries := counter.TakeQueries()
	if res.Omitted == nil || *res.Omitted != *matchingHeld || res.Snapshot.Run.Spec != nil || len(res.Snapshot.Run.Plan) != 0 {
		t.Fatalf("started zero-bound node award did not omit: omitted=%+v spec=%v", res.Omitted, res.Snapshot.Run.Spec != nil)
	}
	assertNoRunsDocumentBlobSelect(t, queries)

	if _, err := tenant.ReadNodeStartup(t.Context(), wrongAttemptAuth, ref, matchingHeld); err == nil {
		t.Fatal("mismatched explicit attempt was unexpectedly authorized")
	}

	delRes, err := tenant.ReadNodeStartup(t.Context(), delegatedAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("delegated node award failed: %v", err)
	}
	if delRes.Omitted != nil || delRes.Snapshot.Run.Spec == nil || len(delRes.Snapshot.Run.Plan) == 0 {
		t.Fatalf("delegated node award unexpectedly omitted: omitted=%+v", delRes.Omitted)
	}

	rewriteSchemaExec(t, s.db, `UPDATE nodes SET capability_prefix='other-prefix' WHERE team='a' AND run_id='run' AND node_id='job'`)
	if _, err := tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld); err == nil {
		t.Fatal("mismatched live capability_prefix authorized direct node award")
	}
	if _, err := tenant.ReadNodeStartup(t.Context(), delegatedAuth, ref, matchingHeld); err == nil {
		t.Fatal("mismatched live capability_prefix authorized delegated node award")
	}
	rewriteSchemaExec(t, s.db, `UPDATE nodes SET capability_prefix='node-award' WHERE team='a' AND run_id='run' AND node_id='job'`)

	planRes, err := tenant.ReadNodeStartup(t.Context(), planAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("live plan award failed: %v", err)
	}
	if planRes.Omitted != nil || planRes.Snapshot.Run.Spec == nil || len(planRes.Snapshot.Run.Plan) == 0 {
		t.Fatalf("plan award unexpectedly omitted: omitted=%+v", planRes.Omitted)
	}

	hereRes, err := tenant.ReadNodeStartup(t.Context(), hereAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("live Here award failed: %v", err)
	}
	if hereRes.Omitted != nil || hereRes.Snapshot.Run.Spec == nil || len(hereRes.Snapshot.Run.Plan) == 0 {
		t.Fatalf("Here award unexpectedly omitted: omitted=%+v", hereRes.Omitted)
	}

	rewriteSchemaExec(t, s.db, `UPDATE triggers SET status='pending',claimed_by=NULL,capability_prefix='',lease_expires_at=NULL,claimed_at=NULL,generation=0 WHERE team='a' AND id='run'`)
	if _, err := tenant.ReadNodeStartup(t.Context(), hereAuth, ref, matchingHeld); err == nil {
		t.Fatal("unclaimed Here award was unexpectedly authorized")
	}
	if _, err := tenant.ReadNodeStartup(t.Context(), planAuth, ref, matchingHeld); err == nil {
		t.Fatal("stale generation plan award was unexpectedly authorized")
	}
	rewriteSchemaExec(t, s.db, `UPDATE triggers SET status='claimed',claimed_by='plan-host',capability_prefix='plan-award',lease_expires_at=?,claimed_at=1,generation=5 WHERE team='a' AND id='run'`, leaseExp)

	evalRes, err := tenant.ReadNodeStartup(t.Context(), evalAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("live eval award failed: %v", err)
	}
	if evalRes.Omitted != nil || evalRes.Snapshot.Run.Spec == nil || len(evalRes.Snapshot.Run.Plan) == 0 {
		t.Fatalf("eval award unexpectedly omitted: omitted=%+v", evalRes.Omitted)
	}

	rewriteSchemaExec(t, s.db, `UPDATE runs SET cancel_requested_at=? WHERE team='a' AND id='run'`, now.UnixNano())
	if _, err := tenant.ReadNodeStartup(t.Context(), evalAuth, ref, matchingHeld); err == nil {
		t.Fatal("eval award unexpectedly succeeded under cancelled run")
	}
	if drainingPlan, err := tenant.ReadNodeStartup(t.Context(), planAuth, ref, matchingHeld); err != nil || drainingPlan.Omitted != nil || drainingPlan.Snapshot.Run.Spec == nil {
		t.Fatalf("draining plan award failed LiveReporting fallback: err=%v omitted=%+v", err, drainingPlan.Omitted)
	}
	rewriteSchemaExec(t, s.db, `UPDATE runs SET cancel_requested_at=NULL WHERE team='a' AND id='run'`)

	rewriteSchemaExec(t, s.db, `UPDATE eval_units SET lease_expires_at=? WHERE team='a' AND run_id='run' AND source_node_id='source' AND source_generation=4`, now.Add(-time.Second).UnixNano())
	if _, err := tenant.ReadNodeStartup(t.Context(), evalAuth, ref, matchingHeld); err == nil {
		t.Fatal("expired eval lease was unexpectedly authorized")
	}

	var rawNodeAuth []byte
	if err := s.db.QueryRowContext(t.Context(), `SELECT authority_json FROM capabilities WHERE prefix='node-award'`).Scan(&rawNodeAuth); err != nil {
		t.Fatal(err)
	}
	var nodeRec CapabilityRecord
	if err := json.Unmarshal(rawNodeAuth, &nodeRec); err != nil {
		t.Fatal(err)
	}
	nodeRec.StartupOmission.RunID = "wrong-run"
	badMarkerJSON, err := json.Marshal(nodeRec)
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, `UPDATE capabilities SET authority_json=? WHERE prefix='node-award'`, badMarkerJSON)
	fallbackRes, err := tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("invalid omission marker broke ordinary full fallback: %v", err)
	}
	if fallbackRes.Omitted != nil || fallbackRes.Snapshot.Run.Spec == nil || len(fallbackRes.Snapshot.Run.Plan) == 0 {
		t.Fatalf("invalid omission marker did not fall back to full snapshot: omitted=%+v", fallbackRes.Omitted)
	}

	revokedAt := now.Add(-time.Second)
	nodeRec.StartupOmission = nil
	nodeRec.Value.RevokedAt = &revokedAt
	revokedJSON, err := json.Marshal(nodeRec)
	if err != nil {
		t.Fatal(err)
	}
	rewriteSchemaExec(t, s.db, `UPDATE capabilities SET revoked_at=?, authority_json=? WHERE prefix='node-award'`, revokedAt.UnixNano(), revokedJSON)
	if _, err := tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld); err == nil {
		t.Fatal("revoked node award was unexpectedly authorized")
	}
	if _, err := tenant.ReadNodeStartup(t.Context(), delegatedAuth, ref, matchingHeld); err == nil {
		t.Fatal("delegated node award with revoked parent was unexpectedly authorized")
	}
}
