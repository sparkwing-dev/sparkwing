package nodehost

import (
	"testing"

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
