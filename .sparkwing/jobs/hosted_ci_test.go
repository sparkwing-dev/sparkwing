package jobs

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	yaml "go.yaml.in/yaml/v3"

	"github.com/sparkwing-dev/sparkwing/pkg/gitenv/testgit"
)

func readHostedCIFile(t *testing.T, rel string) string {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("locate repo root: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(body)
}

func workflowJobStep(t *testing.T, file, job, step string) (jobNode, stepNode *yaml.Node) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/"+file)), &doc); err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	jobNode = mappingValue(mappingValue(&doc, "jobs"), job)
	steps := mappingValue(jobNode, "steps")
	if steps == nil {
		t.Fatalf("%s has no %s job with steps", file, job)
	}
	for _, node := range steps.Content {
		if name := mappingValue(node, "name"); name != nil && name.Value == step {
			return jobNode, node
		}
	}
	t.Fatalf("%s job %s has no %q step", file, job, step)
	return nil, nil
}

func workflowStepScript(t *testing.T, file, job, step string) string {
	t.Helper()
	_, node := workflowJobStep(t, file, job, step)
	run := mappingValue(node, "run")
	if run == nil {
		t.Fatalf("%s job %s step %q runs no script", file, job, step)
	}
	return run.Value
}

func requireStepFailureFailsItsJob(t *testing.T, file, job, step string) {
	t.Helper()
	jobNode, stepNode := workflowJobStep(t, file, job, step)
	if mappingValue(jobNode, "continue-on-error") != nil || mappingValue(stepNode, "continue-on-error") != nil {
		t.Errorf("%s job %s step %q continues on error, so its failure passes the workflow", file, job, step)
	}
	if condition := mappingValue(stepNode, "if"); condition != nil {
		t.Errorf("%s job %s step %q runs only if %s", file, job, step, condition.Value)
	}
}

func runWorkflowStep(dir, script string, env ...string) (string, error) {
	cmd := testgit.Command("bash", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), append([]string{"RUNNER_TEMP=" + dir, "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}, env...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func commitWorkflowFixture(t *testing.T, repo, file string) string {
	t.Helper()
	writeGoFile(t, filepath.Join(repo, file), file)
	gitAddAll(t, repo)
	runTestGit(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", file)
	return strings.TrimSpace(gitRun(t, repo, "rev-parse", "HEAD"))
}

func TestHostedCIProvesThePostgresSuitesRanAgainstARealDatabase(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/ci.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	job := mappingValue(mappingValue(&doc, "jobs"), "postgres")
	if image := mappingValue(mappingValue(mappingValue(job, "services"), "postgres"), "image"); image == nil || image.Value != itPGImage {
		t.Errorf("postgres service image = %v, want %s", image, itPGImage)
	}
	for _, name := range []string{"SPARKWING_REQUIRE_PG", "SPARKWING_REQUIRE_TOOLS"} {
		if value := mappingValue(mappingValue(job, "env"), name); value == nil || value.Value != "1" {
			t.Errorf("postgres job does not set %s to 1, so a test that lacks what it needs skips and the job passes", name)
		}
	}
	requireStepFailureFailsItsJob(t, "ci.yaml", "postgres", "Prove the Postgres-gated tests did not skip")
	prove := workflowStepScript(t, "ci.yaml", "postgres", "Prove the Postgres-gated tests did not skip")
	for outcome, passes := range map[string]bool{
		"--- PASS: TestPgAdvisoryLock (0.01s)": true,
		"--- SKIP: TestPgAdvisoryLock (0.00s)": false,
		"--- FAIL: TestPgAdvisoryLock (0.01s)": false,
	} {
		dir := t.TempDir()
		writeStub(t, dir, "go", `printf '%s\n' "$*" "$GO_OUTPUT"; case "$GO_OUTPUT" in *FAIL*) exit 1 ;; esac`)
		out, err := runWorkflowStep(dir, prove, "GO_OUTPUT="+outcome)
		if (err == nil) != passes || !strings.Contains(out, outcome) {
			t.Errorf("go test printing %q: err=%v, want pass=%v naming the test\n%s", outcome, err, passes, out)
		}
		for _, pkg := range []string{"./internal/store", "./internal/backend", "./internal/controller", "./cmd/sparkwing-controller"} {
			if !slices.Contains(strings.Fields(out), pkg) {
				t.Errorf("the proof step does not test %s, so its PostgreSQL tests run nowhere\n%s", pkg, out)
			}
		}
	}
}

func TestHostedCIChecksThePostgresSigningKeyBeforeTrustingIt(t *testing.T) {
	install := workflowStepScript(t, "ci.yaml", "postgres", "Install a Postgres 17 client")
	checkAt := strings.Index(install, `  $key" | sha256sum -c -`)
	trustAt := strings.Index(install, "signed-by=${key}]")
	if checkAt < 0 || trustAt < checkAt {
		t.Fatal("the lane trusts the downloaded package signing key before it checks the key's digest")
	}
}

func TestCanonicalWorkflowRunsTheCheckedOutEventChange(t *testing.T) {
	stage := workflowStepScript(t, "canonical-gates.yaml", "gate", "Stage the event change")
	const zero = "0000000000000000000000000000000000000000"
	for _, tc := range []struct {
		name, event string
		env         func(first, second string) []string
		staged      string
	}{
		{"a pull request", "pull_request", func(first, _ string) []string { return []string{"PR_BASE_SHA=" + first, "PUSH_BEFORE_SHA="} }, "second\nthird\n"},
		{"a push", "push", func(_, second string) []string { return []string{"PR_BASE_SHA=", "PUSH_BEFORE_SHA=" + second} }, "third\n"},
		{"a first push", "push", func(_, _ string) []string { return []string{"PR_BASE_SHA=", "PUSH_BEFORE_SHA=" + zero} }, "third\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			gitInit(t, repo)
			first, second := commitWorkflowFixture(t, repo, "first"), commitWorkflowFixture(t, repo, "second")
			commitWorkflowFixture(t, repo, "third")
			if out, err := runWorkflowStep(repo, stage, append(tc.env(first, second), "GITHUB_EVENT_NAME="+tc.event)...); err != nil {
				t.Fatalf("stage step: %v\n%s", err, out)
			}
			if got := gitRun(t, repo, "diff", "--cached", "--name-only"); got != tc.staged {
				t.Fatalf("staged change = %q, want %q", got, tc.staged)
			}
		})
	}
}

func TestPullRequestsRaceTheirStagedChange(t *testing.T) {
	job, stage := workflowJobStep(t, "canonical-gates.yaml", "gate", "Stage the event change")
	matrix := mappingValue(mappingValue(mappingValue(job, "strategy"), "matrix"), "gate")
	lists := regexp.MustCompile(`fromJSON\('([^']*)'\)`).FindAllStringSubmatch(matrix.Value, -1)
	if len(lists) == 0 {
		t.Fatalf("canonical gate lanes %q hold no lane list", matrix.Value)
	}
	var lanes []string
	if err := json.Unmarshal([]byte(lists[len(lists)-1][1]), &lanes); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lanes, "race-touched") {
		t.Errorf("pull request lanes = %q, want race-touched among them", lanes)
	}
	if condition := mappingValue(stage, "if"); condition != nil && !slices.Contains(strings.Split(condition.Value, " || "), "matrix.gate == 'race-touched'") {
		t.Errorf("the change is staged only if %s, so race-touched sees no change and passes", condition.Value)
	}
}

func TestCanonicalSourceOverrideRetainsItsWholeGateGraph(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	steps := mappingValue(mappingValue(mappingValue(&doc, "jobs"), "gate"), "steps")
	for _, step := range steps.Content {
		name := mappingValue(step, "name")
		if name == nil || name.Value != "Run canonical gate" {
			continue
		}
		for _, tc := range []struct {
			source, tag string
		}{
			{},
			{source: "v0.68.2"},
			{tag: "v0.68.2"},
		} {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "sparkwing"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-c", mappingValue(step, "run").Value)
			cmd.Env = append(os.Environ(), "RUNNER_TEMP="+dir, "SOURCE_REF="+tc.source, "RELEASE_TAG="+tc.tag, "GITHUB_EVENT_NAME=schedule")
			got, err := cmd.Output()
			want := []string{"run", "gate"}
			if tc.source == "" && tc.tag == "" {
				want = append(want, "--only", "gate")
			}
			want = append(want, "--run-handle-file", filepath.Join(dir, "canonical-run.json"))
			// safety: the hosted broad gate keeps every Go test; an override's older source may not know the flag.
			if tc.source == "" && tc.tag == "" {
				want = append(want, "--", "--full")
			}
			if err != nil || !slices.Equal(strings.Fields(string(got)), want) {
				t.Errorf("source=%q tag=%q args=%s err=%v, want %v", tc.source, tc.tag, got, err, want)
			}
		}
		return
	}
	t.Fatal("canonical workflow has no broad gate")
}

func TestCanonicalRequiredGateRejectsMissingOrFailedChecks(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	jobs := mappingValue(&doc, "jobs")
	checks := mappingValue(jobs, "gate")
	if got := mappingValue(checks, "name"); got == nil || got.Value != "Canonical / ${{ matrix.gate == 'gate' && 'gate-core' || matrix.gate }}" {
		t.Fatal("matrix jobs must leave the required Canonical / gate name to the aggregate")
	}
	gate := mappingValue(jobs, "required-gate")
	for key, want := range map[string]string{"name": "Canonical / gate", "needs": "gate", "if": "${{ always() }}"} {
		if got := mappingValue(gate, key); got == nil || got.Value != want {
			t.Fatalf("required gate %s = %v, want %s", key, got, want)
		}
	}
	steps := mappingValue(gate, "steps")
	if steps == nil || len(steps.Content) != 1 {
		t.Fatal("required gate must check the combined matrix result")
	}
	step := steps.Content[0]
	result := mappingValue(mappingValue(step, "env"), "RESULT")
	command := mappingValue(step, "run")
	if result == nil || result.Value != "${{ needs.gate.result }}" || command == nil {
		t.Fatal("required gate does not consume the combined matrix result")
	}
	for _, result := range []string{"success", "failure", "cancelled", "skipped", ""} {
		cmd := exec.Command("bash", "-c", command.Value)
		cmd.Env = append(os.Environ(), "RESULT="+result)
		if err := cmd.Run(); (err == nil) != (result == "success") {
			t.Errorf("required gate result %q: %v", result, err)
		}
	}
}

func TestCanonicalPreReleaseRefusesMissingToolSkips(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	var required []string
	for _, step := range mappingValue(mappingValue(mappingValue(&doc, "jobs"), "gate"), "steps").Content {
		if value := mappingValue(mappingValue(step, "env"), "SPARKWING_REQUIRE_TOOLS"); value != nil && value.Value == "1" {
			required = append(required, mappingValue(step, "name").Value)
		}
	}
	if want := "Run canonical pre-release"; !slices.Contains(required, want) {
		t.Fatalf("steps refusing missing-tool skips = %q; set SPARKWING_REQUIRE_TOOLS on %q", required, want)
	}
}

func TestCanonicalPreReleaseUsesItsPostgresService(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	job := mappingValue(mappingValue(&doc, "jobs"), "gate")
	image := mappingValue(mappingValue(mappingValue(job, "services"), "postgres"), "image")
	if image == nil || image.Value != "${{ matrix.gate == 'pre-release' && '"+itPGImage+"' || '' }}" {
		t.Fatal("PostgreSQL service must start only for pre-release")
	}
	if mappingValue(mappingValue(job, "env"), "SPARKWING_TEST_PG_URL") != nil {
		t.Fatal("PostgreSQL URL must be scoped to the pre-release step")
	}
	steps := mappingValue(job, "steps")
	if steps == nil {
		t.Fatal("canonical workflow has no steps")
	}
	found := false
	for _, step := range steps.Content {
		name := mappingValue(step, "name")
		url := mappingValue(mappingValue(step, "env"), "SPARKWING_TEST_PG_URL")
		if name != nil && name.Value == "Run canonical pre-release" {
			found = true
			if url == nil || url.Value != "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable" {
				t.Fatal("pre-release does not address its PostgreSQL service")
			}
		} else if url != nil {
			t.Fatal("PostgreSQL URL escaped the pre-release step")
		}
	}
	if !found {
		t.Fatal("canonical workflow has no pre-release step")
	}
}

func TestCanonicalWorkflowLeavesRoomAroundDeclaredDeadlines(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	minutesNode := mappingValue(mappingValue(mappingValue(&doc, "jobs"), "gate"), "timeout-minutes")
	if minutesNode == nil {
		t.Fatal("canonical gate job declares no workflow timeout")
	}
	want := fmt.Sprintf("${{ (matrix.gate == 'pre-release' || startsWith(matrix.gate, 'race-store-')) && %d || %d }}",
		int((preReleaseRunTimeout+10*time.Minute)/time.Minute),
		int((gateRunTimeout+10*time.Minute)/time.Minute))
	if minutesNode.Value != want {
		t.Fatalf("canonical workflow timeout = %q, want %q to allow setup and cleanup", minutesNode.Value, want)
	}
}

func TestCanonicalWorkflowPrintsStoredDiagnosticsAfterFailure(t *testing.T) {
	stubs := func(t *testing.T) string {
		dir := t.TempDir()
		writeStub(t, dir, "sparkwing", `printf '%s\n' "$@" >"$RUNNER_TEMP/args"`)
		writeStub(t, dir, "git", "echo 0123456789abcdef0123456789abcdef01234567")
		writeGoFile(t, filepath.Join(dir, "bin", "check-hosted-gate-clean.sh"), "exit 0\n")
		writeGoFile(t, filepath.Join(dir, "bin", "report-hosted-run-failure.sh"), `printf '%s\n' "$@" >"$RUNNER_TEMP/args"`)
		return dir
	}
	args := func(t *testing.T, dir, step string, env ...string) []string {
		t.Helper()
		if out, err := runWorkflowStep(dir, workflowStepScript(t, "canonical-gates.yaml", "gate", step), env...); err != nil {
			t.Fatalf("%s: %v\n%s", step, err, out)
		}
		recorded, err := os.ReadFile(filepath.Join(dir, "args"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(recorded))
	}
	for step, env := range map[string][]string{
		"Run canonical gate":                 {"SOURCE_REF=", "RELEASE_TAG=", "GITHUB_EVENT_NAME=push"},
		"Run canonical touched-package race": nil,
		"Run canonical pre-release":          {"SOURCE_REF=", "RELEASE_TAG="},
		"Run canonical store race part":      {"LANE=race-store-1-of-3"},
	} {
		dir := stubs(t)
		got := args(t, dir, step, env...)
		if at := slices.Index(got, "--run-handle-file"); at < 0 || got[at+1] != filepath.Join(dir, "canonical-run.json") {
			t.Errorf("%s args %v publish no run handle for the diagnostics step", step, got)
		}
	}
	dir := stubs(t)
	if got := args(t, dir, "Print failed canonical run diagnostics"); len(got) == 0 || got[0] != filepath.Join(dir, "canonical-run.json") {
		t.Errorf("diagnostics read %v, want the published run handle first", got)
	}
}

func TestANewPushReplacesThePullRequestsOlderChecks(t *testing.T) {
	for _, name := range []string{"ci", "security", "native-cpu-accounting"} {
		var workflow struct {
			On          map[string]yaml.Node `yaml:"on"`
			Concurrency struct {
				Group  string `yaml:"group"`
				Cancel bool   `yaml:"cancel-in-progress"`
			} `yaml:"concurrency"`
		}
		if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/"+name+".yaml")), &workflow); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		if _, ok := workflow.On["pull_request"]; !ok {
			t.Errorf("%s no longer checks pull requests", name)
		}
		if group, ok := strings.CutSuffix(workflow.Concurrency.Group, "-${{ github.event.pull_request.number || github.run_id }}"); !ok || group == "" || !workflow.Concurrency.Cancel {
			t.Errorf("%s concurrency = %+v, want one cancelling group for each pull request, and one of its own for any other run", name, workflow.Concurrency)
		}
	}
}

func TestPullRequestChecksHoldNoWritePermission(t *testing.T) {
	for _, file := range []string{"ci.yaml", "canonical-gates.yaml", "security.yaml"} {
		body := readHostedCIFile(t, ".github/workflows/"+file)
		if strings.Contains(body, "pull_request_target") {
			t.Errorf("%s runs a fork's code with this repository's token through pull_request_target", file)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		scopes := map[string]*yaml.Node{"workflow": mappingValue(&doc, "permissions")}
		jobs := mappingValue(&doc, "jobs")
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			if permissions := mappingValue(jobs.Content[i+1], "permissions"); permissions != nil {
				scopes[jobs.Content[i].Value] = permissions
			}
		}
		for scope, permissions := range scopes {
			if permissions == nil || permissions.Kind != yaml.MappingNode {
				t.Errorf("%s %s does not list its token permissions", file, scope)
				continue
			}
			for i := 0; i+1 < len(permissions.Content); i += 2 {
				name, access := permissions.Content[i].Value, permissions.Content[i+1].Value
				if access == "write" && (file != "security.yaml" || name != "security-events") {
					t.Errorf("%s %s grants %s: write to pull request code", file, scope, name)
				}
			}
		}
	}
}

func TestReleaseIsJudgedByTheCallersVerifier(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	ref, copiedFrom := "", ""
	for _, step := range mappingValue(mappingValue(mappingValue(&doc, "jobs"), "gate"), "steps").Content {
		if checkout := mappingValue(mappingValue(step, "with"), "ref"); checkout != nil {
			ref = checkout.Value
		}
		if name := mappingValue(step, "name"); name != nil && name.Value == "Copy the immutable release verifier" {
			copiedFrom = ref
		}
	}
	if copiedFrom != "${{ github.sha }}" {
		t.Errorf("release verifier is copied from %q, want the caller's commit before the tagged source replaces it", copiedFrom)
	}
	dir := t.TempDir()
	writeStub(t, dir, "sparkwing", "")
	writeStub(t, dir, "git", "echo head")
	writeGoFile(t, filepath.Join(dir, "bin", "check-hosted-gate-clean.sh"), "echo tagged verifier\n")
	writeGoFile(t, filepath.Join(dir, "check-hosted-gate-clean.sh"), "echo caller verifier \"$@\"\n")
	out, err := runWorkflowStep(dir, workflowStepScript(t, "canonical-gates.yaml", "gate", "Run canonical pre-release"),
		"SOURCE_REF=v1.2.3", "RELEASE_TAG=v1.2.3", "RELEASE_SELF_PIN_PATCH_OID=oid")
	if want := "caller verifier --release-self-pin v1.2.3 oid head\n"; err != nil || out != want {
		t.Errorf("release pre-release step printed %q, err=%v, want %q", out, err, want)
	}
}

func TestEveryJobThatRunsChartTestsInstallsAPinnedHelm(t *testing.T) {
	runsCharts := regexp.MustCompile(`sparkwing"? run (gate|pre-release)\b|go test\b.*\s\./(\.\.\.|charts|internal/runners/launcher)`)
	exact := regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	found := 0
	for _, name := range workflowFileNames(t) {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/"+name)), &doc); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		jobs := mappingValue(&doc, "jobs")
		for i := 0; i+1 < len(jobs.Content); i += 2 {
			steps := mappingValue(jobs.Content[i+1], "steps")
			if steps == nil {
				continue
			}
			var helm *yaml.Node
			for _, step := range steps.Content {
				if uses := mappingValue(step, "uses"); uses != nil && strings.HasPrefix(uses.Value, "azure/setup-helm@") {
					helm = step
				}
				run := mappingValue(step, "run")
				if run == nil || !runsCharts.MatchString(run.Value) {
					continue
				}
				found++
				site := name + "/" + jobs.Content[i].Value
				if helm == nil {
					t.Errorf("%s runs chart tests with no earlier azure/setup-helm step; add one", site)
					break
				}
				if version := mappingValue(mappingValue(helm, "with"), "version"); version == nil || !exact.MatchString(version.Value) {
					t.Errorf("%s must give azure/setup-helm an exact version, as vX.Y.Z", site)
				}
				if only := mappingValue(helm, "if"); only != nil && only.Value != "${{ !startsWith(matrix.gate, 'race-store-') }}" {
					t.Errorf("%s installs helm only if %s; every lane but the store race runs chart tests", site, only.Value)
				}
				break
			}
		}
	}
	if found == 0 {
		t.Fatal("no workflow step runs chart tests; teach this test how CI runs them")
	}
}

func TestHostedMutationGuardCoversEveryGitStatus(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	guard := `bash "` + filepath.ToSlash(filepath.Join(root, "bin", "check-hosted-gate-clean.sh")) + `" "$EXPECTED_HEAD"`
	for name, tc := range map[string]struct {
		change func(t *testing.T, repo string)
		report string
	}{
		"an untouched checkout": {func(*testing.T, string) {}, ""},
		"an unstaged edit":      {func(t *testing.T, repo string) { writeGoFile(t, filepath.Join(repo, "tracked"), "edited") }, " M tracked"},
		"a staged new file": {func(t *testing.T, repo string) {
			writeGoFile(t, filepath.Join(repo, "added"), "added")
			gitAddAll(t, repo)
		}, "A  added"},
		"an untracked file in a new directory": {func(t *testing.T, repo string) { writeGoFile(t, filepath.Join(repo, "new", "file"), "new") }, "?? new/file"},
		"a new commit":                         {func(t *testing.T, repo string) { commitWorkflowFixture(t, repo, "later") }, "hosted gate changed HEAD"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			gitInit(t, repo)
			head := commitWorkflowFixture(t, repo, "tracked")
			tc.change(t, repo)
			out, err := runWorkflowStep(repo, guard, "EXPECTED_HEAD="+head)
			if (err == nil) != (tc.report == "") || !strings.Contains(out, tc.report) {
				t.Fatalf("guard err=%v output=%q, want a refusal reporting %q", err, out, tc.report)
			}
		})
	}
}

func TestCanonicalStoreRacePartsCoverEveryPartOnce(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	job := mappingValue(mappingValue(&doc, "jobs"), "gate")
	matrix := mappingValue(mappingValue(mappingValue(job, "strategy"), "matrix"), "gate").Value
	at := strings.LastIndex(matrix[:strings.Index(matrix, "race-store-")], "fromJSON('")
	end := at + strings.Index(matrix[at:], "')")
	if at < 0 || end < at {
		t.Fatalf("matrix %q has no nightly lane list", matrix)
	}
	var lanes []string
	if err := json.Unmarshal([]byte(matrix[at+len("fromJSON('"):end]), &lanes); err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{}
	for _, step := range mappingValue(job, "steps").Content {
		if name := mappingValue(step, "name"); name != nil {
			if run := mappingValue(step, "run"); run != nil {
				scripts[name.Value] = run.Value
			}
		}
	}
	run := func(script string, env ...string) []string {
		t.Helper()
		dir := t.TempDir()
		for path, body := range map[string]string{
			"sparkwing":                      "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"$RUNNER_TEMP/args\"\n",
			"git":                            "#!/bin/sh\necho 0123456789abcdef0123456789abcdef01234567\n",
			"bin/check-hosted-gate-clean.sh": "exit 0\n",
		} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("bash", "-c", script)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), append([]string{"RUNNER_TEMP=" + dir, "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}, env...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("step failed: %v\n%s", err, out)
		}
		args, err := os.ReadFile(filepath.Join(dir, "args"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(args))
	}
	partOf := func(args []string) raceStorePart {
		t.Helper()
		at := slices.Index(args, "--race-store-part")
		if at < 1 || at+2 != len(args) || args[at-1] != "--" {
			t.Fatalf("args %v do not end with -- --race-store-part k/n", args)
		}
		part, err := parseRaceStorePart(args[at+1])
		if err != nil {
			t.Fatal(err)
		}
		return part
	}

	preRelease := scripts["Run canonical pre-release"]
	if args := run(preRelease, "SOURCE_REF=", "RELEASE_TAG="); !slices.Equal(args[len(args)-3:], []string{"--", "--race-store-part", raceStorePartsElsewhere}) {
		t.Fatalf("pre-release args %v, want the store race left to its lanes", args)
	}
	var parts []raceStorePart
	if args := run(preRelease, "SOURCE_REF=v0.68.2", "RELEASE_TAG="); slices.Contains(args, "--race-store-part") {
		t.Fatalf("source override %v must race every store shard in its one pre-release job", args)
	}
	for _, lane := range lanes {
		if !strings.HasPrefix(lane, "race-store-") {
			continue
		}
		args := run(scripts["Run canonical store race part"], "LANE="+lane)
		if !slices.Equal(args[:5], []string{"run", "pre-release", "--start-at", "race-store", "--stop-at"}) || args[5] != "race-store" {
			t.Fatalf("lane %s args %v, want only the race-store step", lane, args)
		}
		parts = append(parts, partOf(args))
	}
	if len(parts) == 0 {
		t.Fatal("no race-store lane")
	}
	count := parts[0].count
	seen := map[int]bool{}
	for _, part := range parts {
		if part.count != count || seen[part.index] {
			t.Fatalf("parts %v disagree on the count or repeat one", parts)
		}
		seen[part.index] = true
	}
	if len(seen) != count || count < 2 {
		t.Fatalf("parts %v do not cover 1..%d", parts, count)
	}
}

func TestHostedControllersUsePrivateHeadlessKeys(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("hosted controller jobs use Linux file permissions")
	}
	for _, item := range []struct{ file, job string }{
		{"canonical-gates.yaml", "gate"}, {"security.yaml", "scan"},
	} {
		t.Run(item.file, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/"+item.file)), &doc); err != nil {
				t.Fatal(err)
			}
			job := mappingValue(mappingValue(&doc, "jobs"), item.job)
			var setup *yaml.Node
			for _, step := range mappingValue(job, "steps").Content {
				if name := mappingValue(step, "name"); name != nil && name.Value == "Prepare isolated controller key" {
					setup = step
				}
			}
			if setup == nil {
				t.Fatal("missing controller key setup")
			}
			env := mappingValue(setup, "env")
			temp := t.TempDir()
			values := map[string]string{}
			for _, key := range []string{"SPARKWING_HOME", "SPARKWING_SECRETS_KEY_FILE"} {
				node := mappingValue(env, key)
				if node == nil {
					t.Fatalf("missing setup %s", key)
				}
				values[key] = strings.ReplaceAll(node.Value, "${{ runner.temp }}", temp)
			}
			if filepath.Dir(values["SPARKWING_SECRETS_KEY_FILE"]) != values["SPARKWING_HOME"] {
				t.Fatal("key is outside private home")
			}
			envFile := filepath.Join(temp, "github-env")
			cmd := exec.Command("bash", "-eu", "-c", mappingValue(setup, "run").Value)
			cmd.Env = append(os.Environ(), "GITHUB_ENV="+envFile, "SPARKWING_HOME="+values["SPARKWING_HOME"], "SPARKWING_SECRETS_KEY_FILE="+values["SPARKWING_SECRETS_KEY_FILE"])
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("setup: %v: %s", err, out)
			}
			exports, err := os.ReadFile(envFile)
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range values {
				if !strings.Contains(string(exports), key+"="+value+"\n") {
					t.Fatalf("later steps do not inherit %s", key)
				}
			}
			key, err := os.ReadFile(values["SPARKWING_SECRETS_KEY_FILE"])
			if err != nil || len(key) != 32 {
				t.Fatalf("private key length=%d: %v", len(key), err)
			}
			info, err := os.Stat(values["SPARKWING_SECRETS_KEY_FILE"])
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("key mode=%o", info.Mode().Perm())
			}
		})
	}
}

func TestCanonicalWorkflowSaysWhenAPushIsJudgedByItsLastCommitOnly(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, step := range mappingValue(mappingValue(mappingValue(&doc, "jobs"), "gate"), "steps").Content {
		if name := mappingValue(step, "name"); name != nil && name.Value == "Stage the event change" {
			script = mappingValue(step, "run").Value
		}
	}
	const missing = "0123456789abcdef0123456789abcdef01234567"
	for name, tc := range map[string]struct {
		event, before string
		warn          bool
	}{
		"rewritten branch": {event: "push", before: missing, warn: true},
		"new branch":       {event: "push", before: strings.Repeat("0", 40), warn: true},
		"ordinary push":    {event: "push"},
		"nightly":          {event: "schedule", before: ""},
	} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			gitInit(t, repo)
			for _, message := range []string{"one", "two", "three"} {
				writeFile(t, filepath.Join(repo, "file"), message)
				gitCommitAll(t, repo, message)
			}
			before := tc.before
			if name == "ordinary push" {
				before = strings.TrimSpace(gitRun(t, repo, "rev-parse", "HEAD~2"))
			}
			cmd := testgit.Command("bash", "-c", script)
			cmd.Dir = repo
			cmd.Env = append(cmd.Env, "GITHUB_EVENT_NAME="+tc.event, "PUSH_BEFORE_SHA="+before, "PR_BASE_SHA=")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("stage step: %v\n%s", err, out)
			}
			if got := strings.Contains(string(out), "::warning::"); got != tc.warn {
				t.Fatalf("warned = %v, want %v:\n%s", got, tc.warn, out)
			}
		})
	}
}
