//go:build unix

package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const (
	fixtureDescribe = `"ok":true,"result":{"pipelines":[{"name":"demo","args":[{"name":"env","type":"string","required":true},{"name":"fast","type":"bool","required":false}]}]}}`
	fixturePlan     = `"ok":true,"result":{"jobs":[{"id":"build","steps":[{"id":"lint","closures":{"skip_if":["build/step/lint/skip_if/0"]}},{"id":"compile","needs":["lint"]},{"id":"test","needs":["compile"]}],"failure_policy":"fail_fast"},{"id":"deploy-prod","deps":["build"],"retry":{"attempts":2},"timeout_ms":60000,"steps":[{"id":"run"}]}]}}`
	fixtureEval     = `"ok":true,"result":{"value":true}}`
)

func fakePlanSDK(t *testing.T, describe, plan, eval string) (bin, requests string) {
	t.Helper()
	dir := t.TempDir()
	bin, requests = filepath.Join(dir, "pipeline"), filepath.Join(dir, "requests")
	for name, body := range map[string]string{"hello": `"ok":true,"result":{"protocol":2,"sdk":{"language":"go","version":"fixture"}}}`, "describe": describe, "plan": plan, "eval": eval} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
[ "$#" = 1 ] && [ "$1" = --sw-node-protocol ] || exit 9
while read -r line <&3; do
  printf '%s\n' "$line" >> ` + requests + `
  id=$(printf '%s' "$line" | sed 's/.*"id":"\([^"]*\)".*/\1/')
  op=$(printf '%s' "$line" | sed 's/.*"op":"\([^"]*\)".*/\1/')
  { printf '{"reply":"%s",' "$id"; cat ` + dir + `/$op; printf '\n'; } >&4
done
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, requests
}

func readRequests(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPlanExplainsJobNamesWhoseLogsWouldCollide(t *testing.T) {
	bin, _ := fakePlanSDK(t, fixtureDescribe, `"ok":true,"result":{"jobs":[{"id":"Build","steps":[{"id":"run"}]},{"id":"build","steps":[{"id":"run"}]}]}}`, fixtureEval)
	_, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--env", "prod"}, "plan")
	want := `demo: invalid plan at jobs[1].id: job IDs "Build" and "build" differ only by letter case, so their logs share a directory on a case-insensitive filesystem; rename one`
	if err == nil || err.Error() != want {
		t.Fatalf("plan error = %v\nwant %s", err, want)
	}
}

func TestPlanRendersThePlanDocument(t *testing.T) {
	bin, requests := fakePlanSDK(t, fixtureDescribe, fixturePlan, fixtureEval)
	planned, err := planOverProtocol(context.Background(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--env", "prod", "--fast"}, "plan")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := previewPlan(planned, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	got := captureStdout(t, func() { printPlanPreview(&doc) })
	want := `Plan: demo
Range: --start-at=- --stop-at=test
Args:
  env=prod
  fast=true
  Job "build" [would_run]
    Step "lint" [may_skip (user_skipif)]
      reason: SkipIf is evaluated at run time
    Step "compile" [would_run]
      needs: lint
    Step "test" [would_run]
      needs: compile
  Job "deploy-prod" [would_run]
    Step "run" [would_run]
`
	if got != want {
		t.Fatalf("plan output:\n%s\nwant:\n%s", got, want)
	}
	reqs := readRequests(t, requests)
	for _, sent := range []string{
		`"op":"describe"`,
		`"op":"plan","pipeline":"demo","args":{"env":"prod","fast":"true"},"run":{"run_id":"plan","pipeline":"demo"}}`,
	} {
		if !strings.Contains(reqs, sent) {
			t.Fatalf("requests:\n%s\nlack %s", reqs, sent)
		}
	}
}

// safety: a skip_if predicate is customer code, so inspection must never send the eval that runs it.
func TestPlanNeverEvaluatesSkipIf(t *testing.T) {
	bin, requests := fakePlanSDK(t, fixtureDescribe, fixturePlan, fixtureEval)
	planned, err := planOverProtocol(context.Background(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--env", "prod"}, "plan")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := previewPlan(planned, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if reqs := readRequests(t, requests); strings.Contains(reqs, `"op":"eval"`) {
		t.Fatalf("plan evaluated a closure:\n%s", reqs)
	}
	if lint := doc.Jobs[0].Work.Steps[0]; lint.Decision != "may_skip" || lint.SkipReason != "user_skipif" {
		t.Fatalf("lint = %+v, want may_skip from an unevaluated SkipIf", lint)
	}
	if doc.Jobs[0].Decision != "would_run" {
		t.Fatalf("build = %+v, want would_run", doc.Jobs[0])
	}
}

func TestPlanRangeSkipsStepsOutsideTheBounds(t *testing.T) {
	bin, _ := fakePlanSDK(t, fixtureDescribe, fixturePlan, `"ok":true,"result":{"value":false}}`)
	planned, err := planOverProtocol(context.Background(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--env", "prod"}, "plan")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := previewPlan(planned, "compile", "")
	if err != nil {
		t.Fatal(err)
	}
	steps := doc.Jobs[0].Work.Steps
	if steps[0].SkipReason != "range_skip" || steps[0].SkipDetail != "upstream of --start-at=compile" || steps[1].Decision != "would_run" {
		t.Fatalf("steps = %+v", steps)
	}
	if _, err := previewPlan(planned, "compil", ""); err == nil || !strings.Contains(err.Error(), `did you mean "compile"?`) {
		t.Fatalf("err = %v, want a suggestion", err)
	}
}

func TestPlanErrorsNameTheirCause(t *testing.T) {
	for name, tc := range map[string]struct {
		plan    string
		args    []string
		want    string
		invalid bool
	}{
		"invalid_args": {
			plan:    fixturePlan,
			want:    `demo: invalid arguments: argument --env is required`,
			invalid: true,
		},
		"unknown flag": {
			plan:    fixturePlan,
			args:    []string{"--bogus", "x"},
			want:    "demo: invalid arguments: unknown flag --bogus",
			invalid: true,
		},
		"plan_failed": {
			plan: `"ok":false,"error":{"code":"plan_failed","message":"env boom cannot be planned"}}`,
			args: []string{"--env", "boom"},
			want: "demo: the pipeline's Plan failed: env boom cannot be planned",
		},
	} {
		t.Run(name, func(t *testing.T) {
			bin, _ := fakePlanSDK(t, fixtureDescribe, tc.plan, fixtureEval)
			_, err := planOverProtocol(context.Background(), pipelineentry.Binary(bin), t.TempDir(), "demo", tc.args, "plan")
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) || isInvalidArgs(err) != tc.invalid {
				t.Fatalf("err = %v (invalid_args %v), want %q", err, isInvalidArgs(err), tc.want)
			}
		})
	}
}

func TestPlanStopsAtTheDeadline(t *testing.T) {
	bin, _ := fakePlanSDK(t, fixtureDescribe, fixturePlan, fixtureEval)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nwhile read -r line <&3; do :; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := planOverProtocol(ctx, pipelineentry.Binary(bin), t.TempDir(), "demo", nil, "plan"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

func TestPlanParserRetainsPipelineArgumentsAfterSeparator(t *testing.T) {
	parsed, help, err := parsePipelinePlanArgs([]string{"--pipeline", "deploy-prod", "--", "--region", "us-east", "--image", "release"})
	if err != nil || help || parsed.pipeline != "deploy-prod" || strings.Join(parsed.passthrough, " ") != "--region us-east --image release" {
		t.Fatalf("inspection arguments: %+v help=%v err=%v", parsed, help, err)
	}
}

func TestPlanInspectionMasksSecretArgumentsAndErrors(t *testing.T) {
	describe := `"ok":true,"result":{"pipelines":[{"name":"demo","args":[{"name":"token","type":"string","required":true,"secret":true}]}]}}`
	secret := "private-inspection-token"
	for _, response := range []string{fixturePlan, `"ok":false,"error":{"code":"plan_failed","message":"` + secret + `","hint":"` + secret + `","details":{"value":"` + secret + `"}}}`} {
		bin, requests := fakePlanSDK(t, describe, response, fixtureEval)
		planned, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--token", secret}, "plan")
		var output strings.Builder
		if err != nil {
			if writeErr := writeInvocationError(&output, err, func(w io.Writer, failure *apierr.Error) error {
				return json.NewEncoder(w).Encode(hosterr.Envelope{Error: failure})
			}); writeErr != nil {
				t.Fatal(writeErr)
			}
		} else {
			preview, err := previewPlan(planned, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(&output).Encode(preview); err != nil {
				t.Fatal(err)
			}
		}
		if strings.Contains(output.String(), secret) || !strings.Contains(output.String(), "***") {
			t.Fatalf("secret visible or classification lost: %s", &output)
		}
		if !strings.Contains(readRequests(t, requests), `"token":"`+secret+`"`) {
			t.Fatal("SDK planning did not receive the execution value")
		}
	}
}

func TestInspectionHelpReportsIncompleteDiscovery(t *testing.T) {
	describe := `"ok":true,"result":{"pipelines":[{"name":"deploy","args":[{"name":"target","type":"string","required":true}]},{"name":"broken","args":[],"error":{"code":"sdk_error","message":"unknown-private-value"}}]}}`
	bin, _ := fakePlanSDK(t, describe, fixturePlan, fixtureEval)
	inspection, err := inspectionCommand(pipelineentry.Binary(bin), t.TempDir(), "deploy")
	if err != nil {
		t.Fatal(err)
	}
	_, err = inspection.presentation(t.Context())
	if err == nil || !strings.Contains(err.Error(), "pipeline discovery incomplete (details withheld: secrets not yet known)") || strings.Contains(err.Error(), "unknown-private-value") {
		t.Fatalf("help diagnostic = %v", err)
	}
}

func FuzzPlanInspectionDoesNotDisplaySecrets(f *testing.F) {
	f.Add([]byte("token"), false)
	f.Add([]byte("quotes\"\n"), true)
	f.Fuzz(func(t *testing.T, input []byte, fail bool) {
		if len(input) > 1024 {
			return
		}
		secret := "private-token-" + hex.EncodeToString(input)
		encoded := base64.StdEncoding.EncodeToString([]byte(secret))
		describe := `"ok":true,"result":{"pipelines":[{"name":"demo","args":[{"name":"token","type":"string","required":true,"secret":true}]}]}}`
		response := fixturePlan
		if fail {
			response = `"ok":false,"error":{"code":"plan_failed","message":"` + secret + `","hint":"` + encoded + `","details":{"token":"` + encoded + `"}}}`
		}
		bin, _ := fakePlanSDK(t, describe, response, fixtureEval)
		planned, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--token", secret}, "plan")
		var output strings.Builder
		if fail {
			if err == nil {
				t.Fatal("failed plan succeeded")
			}
			if err := writeInvocationError(&output, err, func(w io.Writer, failure *apierr.Error) error {
				return json.NewEncoder(w).Encode(hosterr.Envelope{Error: failure})
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			preview, err := previewPlan(planned, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := json.NewEncoder(&output).Encode(preview); err != nil {
				t.Fatal(err)
			}
		}
		if strings.Contains(output.String(), secret) || strings.Contains(output.String(), encoded) {
			t.Fatalf("classified value escaped: %s", &output)
		}
	})
}

func TestPlanPreviewUsesJobVocabulary(t *testing.T) {
	bin, _ := fakePlanSDK(t, fixtureDescribe, fixturePlan, fixtureEval)
	planned, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--env", "prod"}, "plan")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := previewPlan(planned, "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	if _, found := value["jobs"]; !found {
		t.Fatal("plan preview omitted jobs")
	}
	if _, found := value["nodes"]; found {
		t.Fatal("plan preview exposed removed nodes field")
	}
}

func TestPlanPreviewJSONRetainsNormalizedRunnerLabels(t *testing.T) {
	dir := t.TempDir()
	writeSDKFixture(t, dir, `package main
import (
 "context"
 sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)
type pipeline struct{ sw.Base }
func (pipeline) Plan(_ context.Context, p *sw.Plan, _ sw.NoInputs, _ sw.RunContext) error {
 sw.Job(p,"labels",func(context.Context) error {return nil}).
  Requires("", " sparkwing-2cpu ", "sparkwing-2cpu", "sparkwing-2cpu").
  Prefers("", " nearby ", "nearby")
 sw.Job(p,"unconstrained",func(context.Context) error {return nil})
 return nil
}
func main(){sw.Register("labels",func() sw.Pipeline[sw.NoInputs]{return pipeline{}});sw.Main()}
`)
	bin := filepath.Join(dir, "pipeline")
	build := exec.CommandContext(t.Context(), "go", "-C", dir, "build", "-mod=mod", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build SDK fixture: %v\n%s", err, output)
	}
	plan, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), dir, "labels", nil, "plan")
	if err != nil {
		t.Fatal(err)
	}
	preview, err := previewPlan(plan, "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Jobs []struct {
			Requires []string `json:"requires"`
			Prefers  []string `json:"prefers"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Jobs) != 2 || !slices.Equal(doc.Jobs[0].Requires, []string{"sparkwing-2cpu"}) || !slices.Equal(doc.Jobs[0].Prefers, []string{"nearby"}) {
		t.Fatalf("plan JSON lost normalized runner labels: %s", raw)
	}
	if len(doc.Jobs[1].Requires) != 0 || len(doc.Jobs[1].Prefers) != 0 {
		t.Fatalf("unconstrained job gained runner labels: %s", raw)
	}
}

func dryRunPreview(t *testing.T) planPreviewDoc {
	t.Helper()
	parsed, _, err := parsePipelinePlanArgs([]string{"--pipeline", "demo", "--dry-run"})
	if err != nil || !parsed.dryRun {
		t.Fatalf("dry-run option: %+v, %v", parsed, err)
	}
	plan := strings.Replace(fixturePlan, `"id":"compile"`, `"id":"compile","has_dry_run":true`, 1)
	plan = strings.Replace(plan, `"id":"test"`, `"id":"test","safe_without_dry_run":true`, 1)
	bin, requests := fakePlanSDK(t, fixtureDescribe, plan, fixtureEval)
	entry, err := inspectionCommand(pipelineentry.Binary(bin), t.TempDir(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	entry.input.Run.DryRun = parsed.dryRun
	planned, err := planPipelineEntry(t.Context(), entry, "demo", []string{"--env", "prod"})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := previewPlan(planned, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readRequests(t, requests), `"dry_run":true`) {
		t.Fatal("planner did not receive dry-run context")
	}
	if strings.Contains(readRequests(t, requests), `"op":"eval"`) {
		t.Fatal("preview evaluated SkipIf")
	}
	return doc
}

func TestPlanDryRunPlain(t *testing.T) {
	doc := dryRunPreview(t)
	got := captureStdout(t, func() { printPlanPreview(&doc) })
	for _, want := range []string{
		`Step "lint" [may_skip (user_skipif)]`,
		`Step "compile" [would_dry_run]`,
		`Step "test" [would_run]`,
		`Job "deploy-prod" [would_skip (all_steps_skipped)]`,
		`Step "run" [would_skip (no_dry_run_defined)]`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("output lacks %s:\n%s", want, got)
		}
	}
}

func TestPlanDryRunJSON(t *testing.T) {
	doc := dryRunPreview(t)
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var decoded planPreviewDoc
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	steps := decoded.Jobs[0].Work.Steps
	if steps[0].Decision != "may_skip" || steps[1].Decision != "would_dry_run" || steps[2].Decision != "would_run" ||
		decoded.Jobs[1].Decision != "would_skip" || decoded.Jobs[1].Work.Steps[0].SkipReason != "no_dry_run_defined" {
		t.Fatalf("dry-run JSON: %s", raw)
	}
}

func TestPlanRejectsUnsupportedJobSize(t *testing.T) {
	plan := strings.Replace(fixturePlan, `"id":"build"`, `"id":"build","requires":["sparkwing-3cpu"]`, 1)
	bin, _ := fakePlanSDK(t, fixtureDescribe, plan, fixtureEval)
	_, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), t.TempDir(), "demo", []string{"--env", "prod"}, "plan")
	if err == nil || !strings.Contains(err.Error(), "sparkwing-3cpu") {
		t.Fatalf("unsupported job size must refuse preview, got %v", err)
	}
}

func TestPlanUsesEffectiveCheckoutRequirements(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, label string
		refused           bool
	}{
		{"default unsupported", "defaults: {requires: [sparkwing-3cpu]}", "", true},
		{"default supported", "defaults: {requires: [sparkwing-2cpu]}", "sparkwing-2cpu", false},
		{"pipeline override", "defaults: {requires: [sparkwing-3cpu]}\npipelines: [{name: demo, entrypoint: demo, requires: [sparkwing-4cpu]}]", "sparkwing-4cpu", false},
		{"custom alternative", "defaults: {requires: ['pool=custom, sparkwing-2cpu']}", "pool=custom, sparkwing-2cpu", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.Mkdir(filepath.Join(directory, ".sparkwing"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, ".sparkwing", "sparkwing.yaml"), []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			bin, _ := fakePlanSDK(t, fixtureDescribe, fixturePlan, fixtureEval)
			got, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), directory, "demo", []string{"--env", "prod"}, "plan")
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "sparkwing-3cpu") {
					t.Fatalf("unsupported defaults: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			doc, err := previewPlan(got, "", "")
			if err != nil {
				t.Fatal(err)
			}
			for _, job := range doc.Jobs {
				if !slices.Equal(job.Requires, []string{tc.label}) {
					t.Fatalf("job %s requires %v, want %s", job.ID, job.Requires, tc.label)
				}
			}
		})
	}
}

func TestPlanRejectsSecretCheckoutLabels(t *testing.T) {
	const secret = "private-inspection-token"
	describe := `"ok":true,"result":{"pipelines":[{"name":"demo","args":[{"name":"token","type":"string","required":true,"secret":true}]}]}}`
	for _, layer := range []string{"defaults", "pipeline", "losing-defaults"} {
		for _, label := range []string{"requires", "prefers", "profile"} {
			if label == "profile" && layer != "pipeline" {
				continue
			}
			t.Run(layer+"/"+label, func(t *testing.T) {
				directory := t.TempDir()
				if err := os.Mkdir(filepath.Join(directory, ".sparkwing"), 0o700); err != nil {
					t.Fatal(err)
				}
				value, safe := "[pool="+secret+"]", "[linux]"
				if label == "profile" {
					value, safe = secret, "safe"
				}
				config := "defaults: {" + label + ": " + value + "}"
				if layer == "pipeline" {
					config = "pipelines: [{name: demo, entrypoint: demo, " + label + ": " + value + "}]"
				} else if layer == "losing-defaults" {
					config += "\npipelines: [{name: demo, entrypoint: demo, " + label + ": " + safe + "}]"
				}
				if err := os.WriteFile(filepath.Join(directory, ".sparkwing", "sparkwing.yaml"), []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
				bin, _ := fakePlanSDK(t, describe, fixturePlan, fixtureEval)
				_, err := planOverProtocol(t.Context(), pipelineentry.Binary(bin), directory, "demo", []string{"--token", secret}, "plan")
				var failure *apierr.Error
				if !errors.As(err, &failure) || failure.Code != hosterr.SecretInIdentifier {
					t.Fatalf("effective secret label must refuse with secret_in_identifier, got %v", err)
				}
				if strings.Contains(err.Error(), secret) {
					t.Fatal("secret escaped through refusal")
				}
			})
		}
	}
}
