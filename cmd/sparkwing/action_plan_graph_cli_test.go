//go:build unix

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestPipelinePlanGraphThroughCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI and a Go pipeline")
	}
	repo := initSnapshotRepo(t)
	dir := filepath.Join(repo, ".sparkwing")
	marker := filepath.Join(t.TempDir(), "callback-ran")
	cli := buildSubmitCLI(t)
	writeSDKFixture(t, dir, fmt.Sprintf(graphCLIPipeline, "`flag:\"label\"`", marker))
	writeRepoFile(t, filepath.Join(dir, "sparkwing.yaml"), "pipelines:\n  - name: demo\n    entrypoint: demo\n    profile: stage\n  - name: approval-only\n    entrypoint: approval-only\n")
	t.Setenv("SPARKWING_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("SPARKWING_CONFIG", filepath.Join(t.TempDir(), "missing.yaml"))
	invoke := func(pipeline string, args ...string) (string, string, error) {
		t.Helper()
		command := exec.CommandContext(t.Context(), cli, append([]string{"pipeline", "plan", "--pipeline", pipeline}, args...)...)
		command.Dir = repo
		var stderr strings.Builder
		command.Stderr = &stderr
		stdout, err := command.Output()
		return string(stdout), stderr.String(), err
	}
	success := func(args ...string) string {
		t.Helper()
		stdout, stderr, err := invoke("demo", args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s\n%s", args, err, stdout, stderr)
		}
		return stdout
	}

	stdout := success("--graph", "-o", "json", "--dry-run", "--start-at", "upload", "--stop-at", "verify", "--", "--label", "private-input")
	var graph planGraphDoc
	if err := json.Unmarshal([]byte(stdout), &graph); err != nil {
		t.Fatalf("decode graph: %v\n%s", err, stdout)
	}
	if graph.Kind != "plan_graph" || graph.Pipeline != "demo" || !graph.DryRun || graph.StartAt != "upload" || graph.StopAt != "verify" || len(graph.Jobs) != 2 {
		t.Fatalf("graph header: %s", stdout)
	}
	if strings.Contains(stdout, "private-input") || strings.Contains(stdout, "/skip_if/") || strings.Contains(stdout, ":null") {
		t.Fatalf("graph exposed a value, a predicate handle, or a null array: %s", stdout)
	}
	publish := graph.Jobs[1]
	if publish.ID != "publish" || !slices.Equal(publish.Needs, []string{"check"}) || publish.Guard != "unknown" || len(publish.Steps) != 4 {
		t.Fatalf("publish: %+v", publish)
	}
	for i, want := range []struct{ id, exclusion, mode, guard string }{
		{"prepare", "outside --start-at=upload --stop-at=verify range", "safe_real_body", "none_declared"},
		{"upload", "", "dry_run_body", "unknown"},
		{"verify", "", "no_dry_run_body", "none_declared"},
		{"notify", "outside --start-at=upload --stop-at=verify range", "no_dry_run_body", "none_declared"},
	} {
		got := publish.Steps[i]
		if got.ID != want.id || got.RangeSkip != want.exclusion || got.BodyMode != want.mode || got.Guard != want.guard {
			t.Errorf("step %d = %+v, want %+v", i, got, want)
		}
	}
	if step := graph.Jobs[0].Steps[0]; step.ID != "run" || step.RangeSkip != "" {
		t.Errorf("range in publish constrained check: %+v", step)
	}
	if got := success("--graph", "-o", "plain"); got != "check\npublish\n" {
		t.Errorf("plain graph = %q", got)
	}
	pretty := success("--graph", "-o", "pretty", "--dry-run")
	for _, want := range []string{"Pinned: profile stage", "Plan graph: demo", "Mode: dry run", "SkipIf outcome unknown", `Step "upload" [dry run body if reached]`} {
		if !strings.Contains(pretty, want) {
			t.Errorf("pretty graph lacks %q:\n%s", want, pretty)
		}
	}
	help := success("--help", "-o", "plain")
	if !strings.Contains(help, "--graph") || !strings.Contains(help, "body mode each step would use if reached") {
		t.Errorf("default help omits graph or its dry-run behavior:\n%s", help)
	}

	hostPlan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
		{ID: "check", Steps: []nodewire.StepSpec{{ID: "run"}}},
		{ID: "publish", Steps: []nodewire.StepSpec{
			{ID: "prepare"},
			{ID: "upload", Needs: []string{"prepare"}},
			{ID: "verify", Needs: []string{"upload"}},
			{ID: "notify", Needs: []string{"prepare"}},
		}},
	}}
	for _, tc := range []struct {
		name, pipeline, start, stop, reason string
		doc                                 nodewire.PlanDoc
	}{
		{"inverted", "demo", "verify", "upload", "selects no steps", hostPlan},
		{"disconnected", "demo", "upload", "notify", "selects no steps", hostPlan},
		{"unknown", "demo", "uploadd", "", "did you mean", hostPlan},
		{"approval only", "approval-only", "upload", "", "no steps registered", nodewire.PlanDoc{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := nodehost.ValidateStepRange(tc.doc, tc.start, tc.stop)
			if want == nil || !strings.Contains(want.Error(), tc.reason) {
				t.Fatalf("host range error = %v, want %q", want, tc.reason)
			}
			args := []string{"--graph", "-o", "json", "--start-at", tc.start}
			if tc.stop != "" {
				args = append(args, "--stop-at", tc.stop)
			}
			stdout, stderr, err := invoke(tc.pipeline, args...)
			if err == nil || stdout != "" || !strings.Contains(strings.ReplaceAll(stderr, `\"`, `"`), want.Error()) {
				t.Fatalf("invalid graph window: %v\nstdout: %s\nstderr: %s\nwant: %s", err, stdout, stderr, want)
			}
		})
	}
	legacy := success("-o", "json", "--dry-run", "--start-at", "verify", "--stop-at", "upload", "--", "--label", "visible-input")
	var preview planPreviewDoc
	if err := json.Unmarshal([]byte(legacy), &preview); err != nil || preview.ResolvedArgs["label"] != "visible-input" ||
		len(preview.Jobs) != 2 || preview.Jobs[1].Decision != "would_skip" || preview.Jobs[1].SkipReason != "all_steps_skipped" || strings.Contains(legacy, "plan_graph") {
		t.Fatalf("legacy preview changed: %v\n%s", err, legacy)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview called a callback: marker stat returned %v", err)
	}
}

const graphCLIPipeline = `package main

import (
	"context"
	"os"
	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

type inputs struct { Label string %s }
type demo struct { sw.Base }
type work func(*sw.Work) *sw.WorkStep

func (w work) Work(plan *sw.Work) (*sw.WorkStep, error) { return w(plan), nil }

func (demo) Plan(_ context.Context, p *sw.Plan, _ inputs, rc sw.RunContext) error {
	if rc.Pipeline == "approval-only" {
		p.Approval("gate", sw.ApprovalConfig{Message: "Review the release"})
		return nil
	}
	body := func(context.Context) error { return os.WriteFile(%q, []byte("called"), 0600) }
	guard := func(ctx context.Context) bool { _ = body(ctx); return false }
	check := sw.Job(p, "check", body)
	generated := check.Generate(func(ctx context.Context, _ *sw.Plan) error { return body(ctx) })
	sw.Job(p, "publish", work(func(w *sw.Work) *sw.WorkStep {
		prepare := sw.Step(w, "prepare", body).SafeWithoutDryRun()
		upload := sw.Step(w, "upload", body).Needs(prepare).DryRun(body).SkipIf(guard)
		verify := sw.Step(w, "verify", body).Needs(upload)
		sw.Step(w, "notify", body).Needs(prepare)
		return verify
	})).Needs(check).NeedsGenerated(generated).SkipIf(guard)
	return nil
}

func main() {
	for _, name := range []string{"demo", "approval-only"} {
		sw.Register(name, func() sw.Pipeline[inputs] { return demo{} })
	}
	sw.Main()
}
`
