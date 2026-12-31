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

func workflowJob(t *testing.T, body, id string) string {
	t.Helper()
	marker := "\n  " + id + ":\n"
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("workflow has no %s job", id)
	}
	start += len(marker)
	tail := body[start:]
	for i, line := range strings.SplitAfter(tail, "\n") {
		if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") && strings.HasSuffix(line, ":\n") {
			end := 0
			for _, prior := range strings.SplitAfter(tail, "\n")[:i] {
				end += len(prior)
			}
			return tail[:end]
		}
	}
	return tail
}

func requireWorkflowText(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("workflow is missing %q", want)
		}
	}
}

// safety: an integration branch joins the list, so the contract is that main
// is on it rather than that it is the only name.
func requireWorkflowPushBranches(t *testing.T, body string, want ...string) {
	t.Helper()
	_, after, ok := strings.Cut(body, "  push:\n    branches: [")
	if !ok {
		t.Fatal("hosted CI has no push trigger carrying a branch list")
	}
	list, _, ok := strings.Cut(after, "]")
	if !ok {
		t.Fatal("hosted CI push branch list is unterminated")
	}
	have := strings.Split(list, ",")
	for i := range have {
		have[i] = strings.TrimSpace(have[i])
	}
	for _, name := range want {
		if !slices.Contains(have, name) {
			t.Errorf("hosted CI push branches = %v, want %s among them", have, name)
		}
	}
}

func TestHostedCITriggersCanonicalReadOnlyChecks(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/ci.yaml")
	requireWorkflowText(t, body,
		"  pull_request:\n",
		"permissions:\n  contents: read\n",
		"uses: ./.github/workflows/canonical-gates.yaml",
	)
	requireWorkflowPushBranches(t, body, "main")
	if strings.Contains(body, ": write") {
		t.Fatal("hosted CI grants a write permission")
	}
}

func TestHostedCIProvesThePostgresSuitesRanAgainstARealDatabase(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/ci.yaml")
	job := workflowJob(t, body, "postgres")
	requireWorkflowText(t, job,
		"image: "+itPGImage,
		`SPARKWING_REQUIRE_PG: "1"`,
		`SPARKWING_REQUIRE_TOOLS: "1"`,
		"SPARKWING_TEST_PG_URL: postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable",
		`--health-cmd "pg_isready -U postgres"`,
		"go test -short -timeout 20m -skip 'Postgres|Pg|BackupRestoreDrill' ./internal/store ./internal/backend",
		"go test -v -count=1 -run 'Postgres|Pg|BackupRestoreDrill|^TestRunFiltersTreatSQLMetacharactersAsLiteral$|^TestSecretMutationsTreatSQLMetacharactersAsLiteral$' ./internal/store ./internal/backend ./internal/controller ./cmd/sparkwing-controller",
		`grep -q -- '--- SKIP' "$RUNNER_TEMP/postgres-gated.log"`,
		"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1",
		"actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0",
	)
	proveAt := strings.Index(job, "- name: Prove the Postgres-gated tests did not skip")
	failAt := strings.LastIndex(job, "exit 1")
	if proveAt < 0 || failAt < proveAt {
		t.Fatal("the lane reports a Postgres skip without failing on it")
	}
}

// The backup drill dumps and restores a live database, so it needs client
// binaries at least as new as the service. Without them its Postgres
// subtest skips, and a skip is what the no-skip step exists to catch.
func TestHostedCIGivesTheBackupDrillAPostgres17Client(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/ci.yaml")
	job := workflowJob(t, body, "postgres")
	requireWorkflowText(t, job,
		"SPARKWING_PG_BIN: /usr/lib/postgresql/17/bin",
		"https://www.postgresql.org/media/keys/ACCC4CF8.asc",
		"apt-get install -y --no-install-recommends postgresql-client-17",
		`major="$("$SPARKWING_PG_BIN/pg_dump" --version | awk '{print $3}' | cut -d. -f1)"`,
		"BackupRestoreDrill",
	)
	installAt := strings.Index(job, "- name: Install a Postgres 17 client")
	versionAt := strings.Index(job, "- name: Prove the client is no older than the server")
	suitesAt := strings.Index(job, "- name: Run the Postgres conformance suites")
	if installAt < 0 || versionAt < installAt || suitesAt < versionAt {
		t.Fatal("the lane runs the Postgres suites before it has a client of a proven version")
	}
}

func TestHostedCIChecksThePostgresSigningKeyBeforeTrustingIt(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/ci.yaml")
	job := workflowJob(t, body, "postgres")
	checkAt := strings.Index(job, `  $key" | sha256sum -c -`)
	trustAt := strings.Index(job, "signed-by=${key}]")
	if checkAt < 0 || trustAt < checkAt {
		t.Fatal("the lane trusts the downloaded package signing key before it checks the key's digest")
	}
}

func TestCanonicalWorkflowRunsTheCheckedOutEventChange(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	requireWorkflowText(t, body,
		"  workflow_call:\n",
		"permissions:\n  contents: read\n",
		`gate: ${{ (inputs.source_ref != '' || inputs.release_tag != '') && fromJSON('["gate", "pre-release"]') || ((github.event_name == 'schedule' || github.event_name == 'workflow_dispatch') && fromJSON('["gate", "race-touched", "pre-release", `,
		`|| fromJSON('["gate", "race-touched"]')) }}`,
		"persist-credentials: false",
		"Copy the immutable release verifier",
		`cp bin/check-hosted-gate-clean.sh "$RUNNER_TEMP/check-hosted-gate-clean.sh"`,
		`bash "$RUNNER_TEMP/check-hosted-gate-clean.sh" --release-self-pin`,
		"ref: ${{ inputs.source_ref || github.sha }}",
		"target_sha=\"$(git rev-parse HEAD)\"",
		"git reset --soft \"$base\"",
		"git tag --delete -- \"$RELEASE_TAG\"",
		"-dropreplace=github.com/sparkwing-dev/sparkwing",
		"pkg/scaffold/version.go",
		"gate_selection=(--only gate)",
		"run gate --only race-touched",
		"- name: Stage the event change\n        if: matrix.gate == 'gate' || matrix.gate == 'race-touched'",
		"run pre-release",
	)
	if strings.Contains(body, ": write") {
		t.Fatal("canonical gates grant a write permission")
	}
	verifierCheckoutAt := strings.Index(body, "- name: Checkout immutable release verifier")
	verifierRefAt := strings.Index(body, "ref: ${{ github.sha }}")
	verifierCopyAt := strings.Index(body, "- name: Copy the immutable release verifier")
	sourceCheckoutAt := strings.Index(body, "ref: ${{ inputs.source_ref || github.sha }}")
	verifierRunAt := strings.Index(body, `bash "$RUNNER_TEMP/check-hosted-gate-clean.sh" --release-self-pin`)
	if verifierCheckoutAt < 0 || verifierRefAt < verifierCheckoutAt || verifierCopyAt < verifierRefAt || sourceCheckoutAt < verifierCopyAt || verifierRunAt < sourceCheckoutAt {
		t.Fatal("release verifier is not copied from the caller SHA before tagged-source checkout and execution")
	}
	regenAt := strings.Index(body, `bash bin/regen-api-snapshot.sh "$snapshot_dir"`)
	copyAt := strings.Index(body, `cp "$snapshot_dir/pkg_scaffold.txt" .apidiff/pkg_scaffold.txt`)
	stageAt := strings.Index(body, `git add -- .sparkwing/go.mod .sparkwing/go.sum`)
	hashAt := strings.Index(body, `patch_oid="$(git diff HEAD --binary -- .apidiff/pkg_scaffold.txt .sparkwing/go.mod .sparkwing/go.sum`)
	preReleaseAt := strings.Index(body, `"$RUNNER_TEMP/sparkwing" run pre-release`)
	if stageAt < 0 || regenAt < stageAt || copyAt < regenAt || hashAt < copyAt || preReleaseAt < hashAt {
		t.Fatal("release self-pin snapshot is not regenerated before fingerprinting and pre-release")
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

func TestCanonicalBroadGateOwnsDashboardDependencyInstallation(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	install := "- name: Install dashboard dependencies\n        if: matrix.gate == 'gate'\n        run: pnpm install --frozen-lockfile --ignore-scripts --dir web"
	requireWorkflowText(t, body, install)
	if got := strings.Count(body, "pnpm install --frozen-lockfile --ignore-scripts --dir web"); got != 1 {
		t.Fatalf("dashboard dependency install count = %d, want 1", got)
	}
	installAt := strings.Index(body, install)
	gateAt := strings.Index(body, "- name: Run canonical gate")
	if gateAt < 0 || installAt > gateAt {
		t.Fatal("dashboard dependencies are not installed before the canonical broad gate")
	}
	if strings.Contains(body, "pnpm --dir web run lint") {
		t.Fatal("hosted workflow bypasses the canonical frontend-lint step")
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
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	requireWorkflowText(t, body,
		`--run-handle-file "$RUNNER_TEMP/canonical-run.json"`,
		"- name: Print failed canonical run diagnostics\n        if: ${{ failure() }}\n        continue-on-error: true\n        timeout-minutes: 2",
		`bash "$reporter" "$RUNNER_TEMP/canonical-run.json" "$RUNNER_TEMP/sparkwing" "$RUNNER_TEMP/canonical-run.log"`,
	)
	if got := strings.Count(body, `--run-handle-file "$RUNNER_TEMP/canonical-run.json"`); got != 4 {
		t.Fatalf("canonical run-handle publication count = %d, want broad gate, race, pre-release and store race part", got)
	}
}

func TestCanonicalWorkflowRetainsFailureLog(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	steps := mappingValue(mappingValue(mappingValue(&doc, "jobs"), "gate"), "steps")
	for _, step := range steps.Content {
		if name := mappingValue(step, "name"); name == nil || name.Value != "Retain failed canonical run log" {
			continue
		}
		for key, want := range map[string]string{
			"if":                "${{ failure() }}",
			"continue-on-error": "true",
			"uses":              "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02",
		} {
			if got := mappingValue(step, key); got == nil || got.Value != want {
				t.Fatalf("log artifact %s = %v, want %s", key, got, want)
			}
		}
		for key, want := range map[string]string{
			"name":              "canonical-run-log-${{ matrix.gate }}-${{ github.run_id }}-${{ github.run_attempt }}",
			"path":              "${{ runner.temp }}/canonical-run.log",
			"retention-days":    "14",
			"if-no-files-found": "warn",
		} {
			if got := mappingValue(mappingValue(step, "with"), key); got == nil || got.Value != want {
				t.Fatalf("log artifact %s = %v, want %s", key, got, want)
			}
		}
		return
	}
	t.Fatal("canonical workflow discards its failed run log")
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

func TestCanonicalWorkflowPinsEveryExternalAction(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	requireWorkflowText(t, body,
		"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1",
		"actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0",
		"actions/setup-node@820762786026740c76f36085b0efc47a31fe5020 # v7.0.0",
		"golangci/golangci-lint-action@ba0d7d2ec06a0ea1cb5fa41b2e4a3ab91d21278a # v9.3.0",
		"hashicorp/setup-terraform@dfe3c3f87815947d99a8997f908cb6525fc44e9e # v4.0.1",
		"actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02 # v4.6.2",
	)
}

// safety: most chart tests skip without helm and all of them run whatever version
// is on PATH, so a job that runs them installs the version it names.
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

func TestCanonicalWorkflowUploadsOnlyFailedBrowserEvidence(t *testing.T) {
	body := readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")
	requireWorkflowText(t, body,
		"- name: Upload dashboard browser failure artifacts\n        if: ${{ failure() && matrix.gate == 'gate' && hashFiles('web/test-results/.sparkwing-browser-failed') != '' }}\n        continue-on-error: true\n        uses: actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02 # v4.6.2\n        with:\n          name: dashboard-browser-${{ github.run_id }}-${{ github.run_attempt }}\n          path: |\n            web/test-results/\n            web/playwright-report/\n          if-no-files-found: ignore\n          retention-days: 14",
	)
}

func TestHostedMutationGuardCoversEveryGitStatus(t *testing.T) {
	body := readHostedCIFile(t, "bin/check-hosted-gate-clean.sh")
	requireWorkflowText(t, body,
		"actual_head=\"$(git rev-parse HEAD)\"",
		"git status --porcelain --untracked-files=all",
	)
}

func TestREADMEPublishesStableCIBadge(t *testing.T) {
	body := readHostedCIFile(t, "README.md")
	requireWorkflowText(t, body,
		"actions/workflows/ci.yaml/badge.svg?branch=main",
		"actions/workflows/ci.yaml)",
	)
}

// safety: the store race is split across hosted lanes only because every part
// runs somewhere; a lane dropped from the matrix would ship a store race
// nothing looked at.
func TestCanonicalStoreRacePartsCoverEveryPartOnce(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(readHostedCIFile(t, ".github/workflows/canonical-gates.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	job := mappingValue(mappingValue(&doc, "jobs"), "gate")
	matrix := mappingValue(mappingValue(mappingValue(job, "strategy"), "matrix"), "gate").Value
	// safety: the nightly lane list is the one that carries the store race parts.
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
