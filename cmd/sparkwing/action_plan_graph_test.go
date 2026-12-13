//go:build unix

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestPlanGraphMatchesSchedulerForTypeScript(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "plan-graph-typescript.json"))
	if err != nil {
		t.Fatal(err)
	}
	validation := nodeproto.ValidationContext{Placement: nodeproto.PlacementLocal, Secrets: secrets.NewMasker()}
	doc, err := nodeproto.ValidatePlan(raw, validation)
	if err != nil {
		t.Fatal(err)
	}
	for i := range doc.Jobs {
		switch job := &doc.Jobs[i]; job.ID {
		case "discover":
			job.Artifacts = []string{"manifest"}
		case "publish":
			job.Consumes = []nodewire.ArtifactInput{{Producer: "discover", Into: "staging"}}
		}
	}
	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	doc, err = nodeproto.ValidatePlan(raw, validation)
	if err != nil {
		t.Fatal(err)
	}
	graph, err := previewPlanGraph(planned{pipeline: "release-preview", dryRun: true, doc: doc}, "upload", "verify", validation.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	wantUnavailable := []string{"generator_input_bindings", "generated_job_templates", "guard_input_bindings", "choice_paths", "runtime_outcomes"}
	if !slices.Equal(graph.Unavailable, wantUnavailable) {
		t.Fatalf("unavailable = %v, want %v", graph.Unavailable, wantUnavailable)
	}
	if !slices.Equal(graph.Generators, []planGraphGenerator{
		{ID: "discover/generate/0", SourceJob: "discover", Kind: "opaque", Membership: "unknown"},
	}) {
		t.Fatalf("generators: %+v", graph.Generators)
	}
	snapshot := store.RunSnapshot{Run: store.RunRow{Execution: runstate.Execution{ID: "fixture", Plan: raw}}}
	for _, job := range doc.Jobs {
		spec, err := json.Marshal(job)
		if err != nil {
			t.Fatal(err)
		}
		row := runstate.NodeRow{
			Ref: runspec.NodeRef{RunID: "fixture", NodeID: runspec.NodeID(job.ID)}, Status: runstate.StatusPending, Spec: spec,
		}
		if len(job.Closures.Generate) != 0 {
			row.Expansion = runstate.ExpansionExpected
		}
		snapshot.Nodes = append(snapshot.Nodes, row)
	}
	schedule, err := snapshot.Scheduling()
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.Jobs) != 5 || len(graph.Jobs) != len(schedule.Nodes) {
		t.Fatalf("graph has %d jobs, scheduler has %d, want 5", len(graph.Jobs), len(schedule.Nodes))
	}
	for i, job := range graph.Jobs {
		scheduled := schedule.Nodes[i]
		if job.ID != scheduled.ID || !slices.Equal(job.Needs, scheduled.Deps) ||
			!slices.Equal(job.NeedsIfPresent, scheduled.DepsIfPresent) || !slices.Equal(job.NeedsGenerated, scheduled.NeedsGenerated) ||
			job.OnFailureOf != scheduled.OnFailureOf || job.Approval != (scheduled.Kind == "approval") ||
			job.ContinueOnError != scheduled.ContinueOnError || job.Optional != scheduled.Optional {
			t.Errorf("graph job %+v disagrees with scheduler job %+v", job, scheduled)
		}
	}
	approval, publish, recover := graph.Jobs[2], graph.Jobs[3], graph.Jobs[4]
	if !approval.Approval || !slices.Equal(approval.NeedsIfPresent, []string{"audit", "external-audit"}) || recover.OnFailureOf != "publish" {
		t.Fatalf("approval and recovery: %+v, %+v", approval, recover)
	}
	if !slices.Equal(publish.Needs, []string{"approve"}) || publish.Guard != "unknown" || publish.FailurePolicy != "collect_all" || len(publish.Steps) != 6 {
		t.Fatalf("publish: %+v", publish)
	}
	upload, verify, cleanup := publish.Steps[1], publish.Steps[2], publish.Steps[5]
	if !slices.Equal(upload.Risks, []string{"publish-packages"}) || !slices.Equal(upload.Needs, []string{"prepare"}) ||
		upload.Guard != "unknown" || upload.BodyMode != "dry_run_body" || !upload.ContinueOnError || upload.RangeSkip != "" ||
		!verify.Optional || !verify.ContinueOnError || verify.BodyMode != "safe_real_body" || verify.RangeSkip != "" ||
		!cleanup.Finally || cleanup.RangeSkip == "" {
		t.Fatalf("upload = %+v, verify = %+v, cleanup = %+v", upload, verify, cleanup)
	}
	pretty := captureStdout(t, func() { printPlanGraph(graph) })
	for _, field := range []string{
		`Generator "discover/generate/0" from "discover" (opaque, membership unknown)`,
		`Approval "approve"`, "needs if present: audit, external-audit",
		"needs generated: discover/generate/0", `on failure of: "publish"`,
		"failure policy: collect all", "continue on error", "optional",
		"risks: publish-packages", "finally", "excluded by range:",
	} {
		if !strings.Contains(pretty, field) {
			t.Errorf("pretty graph missing %q:\n%s", field, pretty)
		}
	}
}

func TestPlanGraphAcceptsOlderGoSDKReply(t *testing.T) {
	reply := `"ok":true,"result":{"jobs":[{"id":"build","steps":[{"id":"run"}],"result_step":"run"}]}}`
	bin, requests := fakePlanSDK(t, fixtureDescribe, reply, fixtureEval)
	hello := `"ok":true,"result":{"protocol":2,"sdk":{"language":"go","version":"v0.3.0"}}}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(bin), "hello"), []byte(hello), 0o600); err != nil {
		t.Fatal(err)
	}
	entry, err := inspectionCommand(pipelineentry.Binary(bin), t.TempDir(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planPipelineEntry(t.Context(), entry, "demo", []string{"--env", "sample-arg"})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := previewPlanGraph(plan, "", "", entry.planner.Masker)
	if err != nil {
		t.Fatal(err)
	}
	got := captureStdout(t, func() {
		if err := writePlanGraph(doc, "json"); err != nil {
			t.Fatal(err)
		}
	})
	want := `{"kind":"plan_graph","pipeline":"demo","dry_run":false,"unavailable":["generator_input_bindings","generated_job_templates","guard_input_bindings","choice_paths","runtime_outcomes"],"generators":[],"jobs":[{"id":"build","needs":[],"needs_if_present":[],"needs_generated":[],"guard":"none_declared","steps":[{"id":"run","needs":[],"risks":[],"guard":"none_declared","body_mode_if_reached":"normal"}]}]}`
	if got != want+"\n" {
		t.Fatalf("older SDK graph:\n%s\nwant:\n%s", got, want)
	}
	if got := readRequests(t, requests); strings.Contains(got, `"op":"eval"`) || strings.Contains(got, `"op":"run_step"`) {
		t.Fatalf("inspection called a callback:\n%s", got)
	}
}

func TestPlanGraphRefusesSecretRiskLabels(t *testing.T) {
	const secret = "example-registered-secret"
	masker := secrets.NewMasker()
	if err := masker.Register(secret); err != nil {
		t.Fatal(err)
	}
	doc := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{
		ID: "build", Steps: []nodewire.StepSpec{{ID: "run", Risks: []string{secret}}},
	}}}
	_, err := previewPlanGraph(planned{pipeline: "demo", doc: doc}, "", "", masker)
	if err == nil || !strings.Contains(err.Error(), "plan.jobs[0].steps[0].risks[0]") || strings.Contains(err.Error(), secret) {
		t.Fatalf("risk label refusal should name its location without the value: %v", err)
	}
}
