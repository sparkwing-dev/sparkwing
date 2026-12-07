package nodehost

import (
	"encoding/json"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestCompactAwardRetainsOtherJobsMaskingIdentifiers(t *testing.T) {
	const value = "other-job-qualified-value"
	job := nodewire.JobSpec{ID: "job"}
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{job}}
	spec := runspec.Spec{Resolved: runspec.Resolved{Settings: runspec.ExecutionSettings{Jobs: map[string]runspec.JobExecutionSettings{"job": {}}}}}
	identifiers := []string{"job", "unrelated-" + value}
	shared, err := runspec.CanonicalHash(runspec.JobSealShared(spec, plan, identifiers))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := runspec.HostedJobDigest("run", shared, job, runspec.JobExecutionSettings{})
	if err != nil {
		t.Fatal(err)
	}
	root, proofs, err := runspec.BuildHostedJobSeals([]runspec.Hash{digest})
	if err != nil {
		t.Fatal(err)
	}
	proofs[0].Identifiers = identifiers
	if proofs[0].Root != root {
		t.Fatal("unexpected accepted root")
	}
	snapshot := store.RunSnapshot{Run: store.RunRow{Execution: runstate.Execution{Spec: &spec}}}
	registry := NewMaskRegistry(secrets.NewMasker())
	if err := registry.initializeCompactNamespace(snapshot, AcceptedRun{RunID: "run", Plan: plan, JobSeal: &proofs[0]}); err != nil {
		t.Fatal(err)
	}
	if err := registry.registerValue(value); err == nil {
		t.Fatal("secret registration collided with an accepted identifier from another job")
	}
	if registry.ContainsSecret(value) {
		t.Fatal("rejected secret was registered")
	}
}

func TestCompactExecutionInputsVerifyJobSeal(t *testing.T) {
	job := nodewire.JobSpec{ID: "job"}
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{job}}
	request := runspec.SealedRequest{RunID: "run", Hash: "request", Request: runspec.Request{Team: "team"}}
	identity := engineid.Identity{Version: "v1", ManifestDigest: "manifest", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1"}}
	spec := runspec.Spec{Hash: "spec", PlanHash: "plan", Request: request}
	spec.Resolved.Engine = identity
	spec.Resolved.Settings.Jobs = map[string]runspec.JobExecutionSettings{"job": {}}
	shared, err := runspec.CanonicalHash(runspec.JobSealShared(spec, plan, nil))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := runspec.HostedJobDigest("run", shared, job, runspec.JobExecutionSettings{})
	if err != nil {
		t.Fatal(err)
	}
	_, proofs, err := runspec.BuildHostedJobSeals([]runspec.Hash{digest})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []string{"valid", "tampered"} {
		t.Run(tc, func(t *testing.T) {
			part := plan
			part.Jobs = []nodewire.JobSpec{job}
			if tc == "tampered" {
				part.Jobs[0].Steps = []nodewire.StepSpec{{ID: "changed"}}
			}
			body, err := json.Marshal(part)
			if err != nil {
				t.Fatal(err)
			}
			wire := controllerwire.PlanAccepted{Spec: spec, Plan: body, PlanHash: "plan", JobSeal: &proofs[0]}
			t.Run("run", func(t *testing.T) {
				_, err := NewRunInput(controllerwire.ClaimedUnit{Unit: capability.UnitNode, Delivery: capability.DeliveryDirect, RunID: "run", JobID: "job", Request: request, Accepted: &wire})
				if (err != nil) != (tc == "tampered") {
					t.Fatalf("%s projection: %v", tc, err)
				}
			})
			t.Run("node", func(t *testing.T) {
				accepted, err := acceptedInput("run", wire)
				if err != nil {
					t.Fatal(err)
				}
				hash, err := runspec.CanonicalHash(part.Jobs[0])
				if err != nil {
					t.Fatal(err)
				}
				row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Status: runstate.StatusPending, ClaimedBy: "holder", CapabilityPrefix: "prefix", Generation: 1, SpecHash: string(hash)}
				_, err = NewNodeInput(accepted, row, engine.Resolved{Identity: identity}, nodewire.RunnerIdentity{Name: "runner", Type: "cloud", Labels: []string{}})
				if (err != nil) != (tc == "tampered") {
					t.Fatalf("%s projection: %v", tc, err)
				}
			})
			if tc == "valid" {
				t.Run("expansion", func(t *testing.T) {
					snapshot := store.RunSnapshot{Run: store.RunRow{Execution: runstate.Execution{Spec: &spec}}}
					snapshot.Expansions = []runstate.AcceptedExpansionRow{{}}
					err := NewMaskRegistry(secrets.NewMasker()).initializeCompactNamespace(snapshot, AcceptedRun{RunID: "run", Plan: plan, JobSeal: &proofs[0]})
					if err == nil {
						t.Fatal("compact namespace accepted persisted expansions")
					}
				})
			}
		})
	}
}
