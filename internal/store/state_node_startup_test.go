package store

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestReadNodeStartupSkipsOmissionEligibilityWithoutUsableHeldStamp(t *testing.T) {
	tenant, now, _ := stateFixture(t)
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
		RequestedArgs: map[string]string{"env": "staging"},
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
			Args:       map[string]string{"env": "staging"},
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
	authorityPersist(t, tenant.s, nodeCap)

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
	ref := runspec.NodeRef{RunID: "run", NodeID: "job"}
	matchingHeld := &AcceptedDocumentsIdentity{
		RequestHash: string(sealedReq.Hash),
		SpecHash:    string(sealedSpec.Hash),
		PlanHash:    string(sealedSpec.PlanHash),
		Generation:  3,
	}

	checks := 0
	onNodeStartupOmissionCheck = func() { checks++ }
	defer func() { onNodeStartupOmissionCheck = nil }()

	res, err := tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, nil)
	if err != nil {
		t.Fatalf("unhinted ReadNodeStartup: %v", err)
	}
	if checks != 0 || res.Omitted != nil || res.AcceptedGeneration != 0 || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
		t.Fatalf("unhinted read did not skip omission cleanly: checks=%d omitted=%v gen=%d spec=%v", checks, res.Omitted, res.AcceptedGeneration, res.Snapshot.Run.Spec != nil)
	}
	if len(res.Snapshot.Expansions) != 0 || len(res.Snapshot.MaskRegistrations) != 1 || !slices.Contains(res.Snapshot.MaskRegistrations[0].Values, "sibling-mask-secret-99") {
		t.Fatalf("unhinted read lost non-ancestor masking registration: expansions=%+v masks=%+v", res.Snapshot.Expansions, res.Snapshot.MaskRegistrations)
	}

	for _, tc := range []struct {
		name string
		held *AcceptedDocumentsIdentity
	}{
		{name: "empty held", held: &AcceptedDocumentsIdentity{}},
		{name: "wrong request hash", held: &AcceptedDocumentsIdentity{RequestHash: "wrong", SpecHash: matchingHeld.SpecHash, PlanHash: matchingHeld.PlanHash, Generation: 3}},
		{name: "wrong spec hash", held: &AcceptedDocumentsIdentity{RequestHash: matchingHeld.RequestHash, SpecHash: "wrong", PlanHash: matchingHeld.PlanHash, Generation: 3}},
		{name: "wrong plan hash", held: &AcceptedDocumentsIdentity{RequestHash: matchingHeld.RequestHash, SpecHash: matchingHeld.SpecHash, PlanHash: "wrong", Generation: 3}},
		{name: "wrong generation", held: &AcceptedDocumentsIdentity{RequestHash: matchingHeld.RequestHash, SpecHash: matchingHeld.SpecHash, PlanHash: matchingHeld.PlanHash, Generation: 4}},
	} {
		checks = 0
		res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, tc.held)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if checks != 0 || res.Omitted != nil || res.AcceptedGeneration != 0 || res.Snapshot.Run.Spec == nil || len(res.Snapshot.Run.Plan) == 0 {
			t.Fatalf("%s unexpectedly ran omission check: checks=%d omitted=%v gen=%d", tc.name, checks, res.Omitted, res.AcceptedGeneration)
		}
	}

	checks = 0
	res, err = tenant.ReadNodeStartup(t.Context(), ownerAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("owner ReadNodeStartup: %v", err)
	}
	if checks != 0 || res.Omitted != nil || res.AcceptedGeneration != 0 || res.Snapshot.Run.Spec == nil {
		t.Fatalf("owner read unexpectedly ran omission check: checks=%d omitted=%v", checks, res.Omitted)
	}

	checks = 0
	res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("matching ReadNodeStartup: %v", err)
	}
	if checks != 1 || res.Omitted == nil || *res.Omitted != *matchingHeld || res.AcceptedGeneration != 3 || res.Snapshot.Run.Spec != nil || len(res.Snapshot.Run.Plan) != 0 {
		t.Fatalf("matching read unexpected result: checks=%d omitted=%+v gen=%d spec=%v", checks, res.Omitted, res.AcceptedGeneration, res.Snapshot.Run.Spec != nil)
	}
	if len(res.Snapshot.MaskRegistrations) != 1 || !slices.Contains(res.Snapshot.MaskRegistrations[0].Values, "sibling-mask-secret-99") {
		t.Fatalf("matching read lost non-ancestor masking registration: %+v", res.Snapshot.MaskRegistrations)
	}

	rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET cancel_requested_at=? WHERE team='a' AND run_id='run' AND node_id='job'`, now.UnixNano())
	checks = 0
	res, err = tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, matchingHeld)
	if err != nil {
		t.Fatalf("cancelled ReadNodeStartup: %v", err)
	}
	if checks != 0 || res.Omitted != nil || res.Snapshot.Run.Spec == nil {
		t.Fatalf("cancelled node unexpectedly ran omission check: checks=%d omitted=%v", checks, res.Omitted)
	}
	rewriteSchemaExec(t, tenant.s.db, `UPDATE nodes SET cancel_requested_at=NULL WHERE team='a' AND run_id='run' AND node_id='job'`)

	rewriteSchemaExec(t, tenant.s.db, `UPDATE runs SET spec_json=? WHERE team='a' AND id='run'`, []byte(`{bad-json`))
	checks = 0
	if _, err := tenant.ReadNodeStartup(t.Context(), nodeAuth, ref, nil); err == nil {
		t.Fatal("malformed spec_json unexpectedly succeeded on unhinted read")
	}
	if checks != 0 {
		t.Fatalf("malformed spec_json should fail decode before omission check, got checks=%d", checks)
	}
}
