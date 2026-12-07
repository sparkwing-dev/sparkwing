package runspec

import (
	"slices"
	"testing"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestHostedJobSealRejectsChangedContent(t *testing.T) {
	const run = "run-1"
	jobs := []nodewire.JobSpec{
		{ID: "first", Steps: []nodewire.StepSpec{{ID: "build"}}},
		{ID: "second", Needs: []string{"first"}, Steps: []nodewire.StepSpec{{ID: "test"}}},
		{ID: "third", Needs: []string{"second"}, Steps: []nodewire.StepSpec{{ID: "publish"}}},
	}
	identifiers := []string{"build", "first", "publish", "second", "test", "third"}
	spec := Spec{Hash: "original-spec", PlanHash: "original-plan"}
	plan := nodewire.PlanDoc{Jobs: jobs, Concurrency: []nodewire.ConcurrencySpec{{Group: "shared"}}}
	shared, err := CanonicalHash(JobSealShared(spec, plan, identifiers))
	if err != nil {
		t.Fatal(err)
	}
	digests := make([]Hash, len(jobs))
	for i, job := range jobs {
		digests[i], err = HostedJobDigest(run, shared, job, JobExecutionSettings{})
		if err != nil {
			t.Fatal(err)
		}
	}
	root, proofs, err := BuildHostedJobSeals(digests)
	if err != nil {
		t.Fatal(err)
	}
	for i, job := range jobs {
		part := plan
		part.Jobs = []nodewire.JobSpec{job}
		spec.Resolved.Settings.Jobs = map[string]JobExecutionSettings{job.ID: {}}
		proofs[i].Identifiers = identifiers
		if err := VerifyHostedJobSeal(run, job.ID, root, spec, part, proofs[i]); err != nil {
			t.Fatal(err)
		}
	}
	spec.Resolved.Settings.Jobs = map[string]JobExecutionSettings{"first": {}}
	plan.Jobs = []nodewire.JobSpec{jobs[0]}
	for _, tt := range []struct {
		name   string
		mutate func(*string, *Spec, *nodewire.PlanDoc, *JobSeal)
	}{
		{"tampered job", func(_ *string, _ *Spec, plan *nodewire.PlanDoc, _ *JobSeal) {
			plan.Jobs[0].Steps = []nodewire.StepSpec{{ID: "changed"}}
		}},
		{"forged job and matching digest", func(_ *string, spec *Spec, plan *nodewire.PlanDoc, proof *JobSeal) {
			plan.Jobs[0].Steps = []nodewire.StepSpec{{ID: "forged"}}
			shared, err := CanonicalHash(JobSealShared(*spec, *plan, proof.Identifiers))
			if err != nil {
				t.Fatal(err)
			}
			proof.Digest, err = HostedJobDigest(run, shared, plan.Jobs[0], JobExecutionSettings{})
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"flipped side", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) {
			proof.Siblings[0].Left = !proof.Siblings[0].Left
		}},
		{"mutated sibling", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) {
			proof.Siblings[0].Hash = proof.Digest
		}},
		{"truncated path", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) {
			proof.Siblings = proof.Siblings[:1]
		}},
		{"extended path", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) {
			proof.Siblings = append(proof.Siblings, proof.Siblings[0])
		}},
		{"wrong leaf count", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) { proof.Count++ }},
		{"wrong leaf index", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) { proof.Index++ }},
		{"swapped job", func(_ *string, _ *Spec, plan *nodewire.PlanDoc, proof *JobSeal) {
			plan.Jobs[0], *proof = jobs[1], proofs[1]
		}},
		{"different run", func(run *string, _ *Spec, _ *nodewire.PlanDoc, _ *JobSeal) { *run = "run-2" }},
		{"different digest", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) {
			proof.Digest = proofs[1].Digest
		}},
		{"missing digest", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) { proof.Digest = "" }},
		{"missing identifier", func(_ *string, _ *Spec, _ *nodewire.PlanDoc, proof *JobSeal) {
			proof.Identifiers = proof.Identifiers[1:]
		}},
		{"different plan seal", func(_ *string, spec *Spec, _ *nodewire.PlanDoc, _ *JobSeal) { spec.PlanHash = "another-plan" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gotRun, gotSpec, gotPlan, gotProof := run, spec, plan, proofs[0]
			gotPlan.Jobs = []nodewire.JobSpec{jobs[0]}
			gotProof.Siblings = slices.Clone(gotProof.Siblings)
			tt.mutate(&gotRun, &gotSpec, &gotPlan, &gotProof)
			if err := VerifyHostedJobSeal(gotRun, "first", root, gotSpec, gotPlan, gotProof); err == nil {
				t.Fatal("altered job projection passed verification")
			}
		})
	}
}
