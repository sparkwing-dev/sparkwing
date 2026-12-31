package jobs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	templates "github.com/sparkwing-dev/sparks-core/templates"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
	sparkwing "github.com/sparkwing-dev/sparkwing/sparkwing"
	"github.com/sparkwing-dev/sparkwing/sparkwingtest"
)

func TestTemplateVerifyCLIPathUsesPlatformExecutableName(t *testing.T) {
	dir := filepath.Join("scratch with spaces", "cli")
	for _, tc := range []struct {
		goos string
		name string
	}{
		{goos: "windows", name: "sparkwing.exe"},
		{goos: "linux", name: "sparkwing"},
		{goos: "darwin", name: "sparkwing"},
	} {
		if got, want := templateVerifyCLIPath(dir, tc.goos), filepath.Join(dir, tc.name); got != want {
			t.Errorf("%s executable = %q, want %q", tc.goos, got, want)
		}
	}
}

func TestTemplateVerifierCompilesAndPlansFreshTemplate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI and a fresh template")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	bin := templateVerifyCLIPath(t.TempDir(), runtime.GOOS)
	build := exec.CommandContext(t.Context(), "go", "build", "-p", "1", "-o", bin, "./cmd/sparkwing")
	build.Dir = root
	build.Env = append(os.Environ(), "GOWORK=auto")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build verifier CLI: %v\n%s", err, output)
	}
	ctx := newTestHost(t, sparkwingtest.Options{}).Context(t.Context())
	rendered, _, err := renderVerifyTemplates(ctx, root, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	goEnv, err := readGoEnv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range goEnv {
		t.Setenv(key, value)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SPARKWING_HOME", t.TempDir())
	manifest := rendered["lint-test-go"].Manifest
	manifest.Verify = templates.VerifyCompileOnly
	outcome, err := verifyTemplate(ctx, manifest, verifyEnv{CLI: bin, Root: root, Templates: rendered})
	if err != nil || outcome.Tier != templates.VerifyCompileOnly || outcome.Skipped {
		t.Fatalf("fresh-template verification: %+v: %v", outcome, err)
	}
}

func TestSeedFixture_WritesExpectedFiles(t *testing.T) {
	cases := map[string][]string{
		templates.FixtureNone:         nil,
		templates.FixtureGoModule:     {"go.mod", "main.go", "main_test.go"},
		templates.FixtureDocker:       {"go.mod", "Dockerfile", ".dockerignore"},
		templates.FixtureNodeModule:   {"package.json", "package-lock.json", filepath.Join("test", "smoke.test.js")},
		templates.FixturePythonModule: {"pyproject.toml", filepath.Join("verify_fixture", "__init__.py"), "test_smoke.py"},
	}
	for fixture, want := range cases {
		dir := t.TempDir()
		if err := seedFixture(dir, fixture); err != nil {
			t.Fatalf("seedFixture(%q): %v", fixture, err)
		}
		for _, rel := range want {
			if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
				t.Errorf("fixture %q: missing %s: %v", fixture, rel, err)
			}
		}
	}
}

func TestTemplateRunsShareOneDaemonOutsideTemplateScratch(t *testing.T) {
	stateHome := filepath.Join(t.TempDir(), "shared-state")
	first := templateRunAdmissionEnv(stateHome)["SPARKWING_HOME"]
	second := templateRunAdmissionEnv(stateHome)["SPARKWING_HOME"]
	if first != stateHome || second != stateHome {
		t.Fatalf("template run homes = %q, %q; want shared %q", first, second, stateHome)
	}
}

func TestNormalizeVerifyModulePath_IsStableAcrossScratchDirectories(t *testing.T) {
	var got []string
	for _, initial := range []string{"sparkwing-tv-example-123-pipelines", "sparkwing-tv-example-987-pipelines"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "go.mod")
		if err := os.WriteFile(path, []byte("module "+initial+"\n\ngo 1.26\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mainPath := filepath.Join(dir, "main.go")
		if err := os.WriteFile(mainPath, []byte("package main\nimport _ \""+initial+"/jobs\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := normalizeVerifyModulePath(dir, "example"); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(data))
		mainData, err := os.ReadFile(mainPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(mainData), initial) || !strings.Contains(string(mainData), "example.com/sparkwing/verify/example/pipelines/jobs") {
			t.Fatalf("generated import was not normalized: %q", mainData)
		}
	}
	if got[0] != got[1] || !strings.Contains(got[0], "module example.com/sparkwing/verify/example/pipelines") {
		t.Fatalf("normalized modules differ or are not stable: %q, %q", got[0], got[1])
	}
}

func TestCleanupTemplateScratch_RemovesOnlyVerifierDirectories(t *testing.T) {
	root := t.TempDir()
	staleTemplate := filepath.Join(root, "sparkwing-tv-example-123")
	staleCLI := filepath.Join(root, "sparkwing-template-verify-cli-123")
	retained := []string{
		filepath.Join(root, "other-tool-123"),
		filepath.Join(root, "sparkwing-other-123"),
		filepath.Join(root, "sparkwing-tv"),
		filepath.Join(root, "sparkwing-template-verify-cli"),
		filepath.Join(root, "sparkwing-template-verify-cliother-123"),
	}
	for _, dir := range append([]string{staleTemplate, staleCLI}, retained...) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := cleanupTemplateScratch(root); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []string{staleTemplate, staleCLI} {
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Errorf("verifier scratch %s remains: %v", filepath.Base(stale), err)
		}
	}
	for _, dir := range retained {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("unrelated temp data %s was removed: %v", filepath.Base(dir), err)
		}
	}
}

func TestSeedFixture_RejectsUnknown(t *testing.T) {
	if err := seedFixture(t.TempDir(), "rust-crate"); err == nil {
		t.Fatal("expected error for unknown fixture")
	}
}

func TestGoModuleFixture_HasCoverableStatements(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.2s of real work; the fast class runs under -short")
	}
	testenv.Tool(t, "go")
	dir := t.TempDir()
	if err := seedGoModule(dir); err != nil {
		t.Fatal(err)
	}
	prof := filepath.Join(dir, "cover.out")
	cmd := exec.Command("go", "test", "-coverprofile="+prof, "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	data, err := os.ReadFile(prof)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 {
		t.Fatalf("coverprofile has no statement lines (zero total statements):\n%s", data)
	}
}

func TestSeedMigrations_WritesReversiblePair(t *testing.T) {
	dir := t.TempDir()
	if err := seedMigrations(dir, "db/migrations"); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"db/migrations/0001_init.up.sql", "db/migrations/0001_init.down.sql"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}
}

func TestTemplateSecretsEnv_KeepsTheKeyInTheSharedStateHome(t *testing.T) {
	env := templateSecretsEnv("/state", "/scratch/home")
	if env["SPARKWING_HOME"] != "/state" || env["HOME"] != "/scratch/home" {
		t.Fatalf("env = %v, want the state home and the scratch home", env)
	}
	if got := env["SPARKWING_SECRETS_KEY_FILE"]; got != filepath.Join("/state", "secrets.key") {
		t.Fatalf("key file = %q, want it inside the shared state home", got)
	}
}

func TestFixtureToolchainReady_GoAndNoneAlwaysReady(t *testing.T) {
	for _, fixture := range []string{templates.FixtureNone, templates.FixtureGoModule} {
		if ok, missing := fixtureToolchainReady(context.Background(), fixture); !ok {
			t.Errorf("fixture %q should be ready, missing=%q", fixture, missing)
		}
	}
}

func TestNodeFixture_PassesNpm(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.5s of real work; the fast class runs under -short")
	}
	testenv.Tool(t, "npm")
	dir := t.TempDir()
	if err := seedNodeModule(dir); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ci"}, {"test"}, {"run", "lint"}} {
		result, err := sparkwing.Bash(newTestContext(t), "npm "+strings.Join(args, " ")).Dir(dir).Capture()
		if err != nil {
			t.Fatalf("npm %v: %v\n%s\n%s", args, err, result.Stdout, result.Stderr)
		}
	}
}

func TestPythonFixture_PassesUnittest(t *testing.T) {
	testenv.Tool(t, "python3")
	dir := t.TempDir()
	if err := seedPythonModule(dir); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "-m", "unittest", "discover")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3 -m unittest discover: %v\n%s", err, out)
	}
}

func TestTemplateDryRunEvidenceControlsProofRecording(t *testing.T) {
	for _, tc := range []struct {
		name, jobs, steps string
		partial           bool
	}{
		{
			name:    "job without preview",
			jobs:    `[{"id":"deploy","status":"done","outcome":"skipped","status_detail":"no_dry_run_defined"}]`,
			steps:   `[]`,
			partial: true,
		},
		{
			name:    "successful job with skipped body",
			jobs:    `[{"id":"deploy","status":"done","outcome":"success"}]`,
			steps:   `[{"job_id":"deploy","id":"run","status":"skipped","outcome":"skipped"}]`,
			partial: true,
		},
		{
			name:  "successful deploy leaves recovery unused",
			jobs:  `[{"id":"deploy","status":"done","outcome":"success"},{"id":"rollback","status":"done","outcome":"skipped","reason":"parent_did_not_fail","on_failure_of":"deploy"}]`,
			steps: `[{"job_id":"deploy","id":"run","status":"passed","outcome":"success"}]`,
		},
		{
			name:    "ordinary skipped job still lacks proof",
			jobs:    `[{"id":"deploy","status":"done","outcome":"skipped","reason":"parent_did_not_fail"}]`,
			steps:   `[]`,
			partial: true,
		},
		{
			name:    "recovery without preview still lacks proof",
			jobs:    `[{"id":"deploy","status":"done","outcome":"success"},{"id":"rollback","status":"done","outcome":"skipped","reason":"no_dry_run_defined","on_failure_of":"deploy"}]`,
			steps:   `[{"job_id":"deploy","id":"run","status":"passed","outcome":"success"}]`,
			partial: true,
		},
		{
			name:  "fully executed preview",
			jobs:  `[{"id":"deploy","status":"done","outcome":"success"}]`,
			steps: `[{"job_id":"deploy","id":"run","status":"passed","outcome":"success"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"id":"verify-1","status":"dry_run","jobs":` + tc.jobs + `,"steps":` + tc.steps + `}`
			out, err := classifyTemplateDryRun("verify-1", raw)
			if err != nil {
				t.Fatal(err)
			}
			if out.Skipped != tc.partial || out.RanRunStep == tc.partial || tc.partial && out.SkipReason == "" {
				t.Fatalf("outcome = %+v, want partial=%t and ran=%t", out, tc.partial, !tc.partial)
			}
			dir := t.TempDir()
			recordVerification(t.Context(), dir, "dry-run-digest", "cloudrun-deploy-source", out)
			if proofRecorded(dir, "dry-run-digest") == tc.partial {
				t.Fatalf("proof recorded for partial=%t", tc.partial)
			}
		})
	}
}

func TestTemplateDryRunMissingEvidenceFails(t *testing.T) {
	for _, raw := range []string{
		`not JSON`, `{}`, `{"id":"other","status":"dry_run","jobs":[{}],"steps":[{}]}`,
		`{"id":"verify-1","status":"running","jobs":[{}],"steps":[{}]}`,
		`{"id":"verify-1","status":"dry_run","jobs":[],"steps":[]}`,
		`{"id":"verify-1","status":"dry_run","jobs":[{}]}`,
		`{"id":"verify-1","status":"dry_run","jobs":[{}],"steps":[{}]}`,
	} {
		out, err := classifyTemplateDryRun("verify-1", raw)
		if err == nil || out.RanRunStep {
			t.Fatalf("evidence %s: outcome=%+v, error=%v; want unverified", raw, out, err)
		}
	}
}

func TestTemplateDryRunFailureNamesTheRunAndItsStatus(t *testing.T) {
	_, err := classifyTemplateDryRun("verify-1", `{"id":"verify-1","status":"running","jobs":[{}],"steps":[{}]}`)
	if err == nil || !strings.Contains(err.Error(), "verify-1") || !strings.Contains(err.Error(), "running") {
		t.Fatalf("an unfinished dry run = %v, want its run and status", err)
	}
}

func TestTemplateVerifierRendersLocalTextAndVerificationManifest(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/sparkwing-dev/sparks-core/templates")
	command.Env = append(os.Environ(), "GOWORK=off")
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "templates")
	if err := os.CopyFS(local, os.DirFS(strings.TrimSpace(string(output)))); err != nil {
		t.Fatal(err)
	}
	bodyPath := filepath.Join(local, "lint-test-go", "pipeline.go.tmpl")
	body, err := os.ReadFile(bodyPath)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "\n// local template edit\n"
	if err := os.WriteFile(bodyPath, append(body, marker...), 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(local, "lint-test-go", "template.yaml")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest templates.Manifest
	if err := yaml.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.VerifyTools = []string{"local-tool"}
	raw, err = yaml.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := newTestHost(t, sparkwingtest.Options{}).Context(t.Context())
	t.Setenv("SPARKWING_SPARKS_CORE_DIR", filepath.Dir(local))
	core, err := discoverSparksCore(root)
	if err != nil {
		t.Fatal(err)
	}
	registry, source, err := renderVerifyTemplates(ctx, root, t.TempDir(), core)
	if err != nil {
		t.Fatal(err)
	}
	if source != local {
		t.Fatalf("source = %q, want %q", source, local)
	}
	got := registry["lint-test-go"]
	if !strings.HasSuffix(got.Body, marker) || !slices.Equal(got.Manifest.VerifyTools, manifest.VerifyTools) {
		t.Fatalf("local source was not rendered: %+v", got)
	}
	if err := os.WriteFile(bodyPath, []byte("{{ broken local template"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := renderVerifyTemplates(ctx, root, t.TempDir(), core); err == nil {
		t.Fatal("invalid local template fell back to the published template")
	}
}

func TestDiscoverSparksCoreRefusesACheckoutItCannotUse(t *testing.T) {
	const module = "module github.com/sparkwing-dev/sparks-core/templates\n"
	for name, tc := range map[string]struct {
		seed func(t *testing.T, dir string)
		want string
	}{
		"not a directory": {
			seed: func(t *testing.T, dir string) { writeFile(t, dir, "") },
			want: "SPARKWING_SPARKS_CORE_DIR",
		},
		"unreadable module file": {
			seed: func(t *testing.T, dir string) {
				if err := os.MkdirAll(filepath.Join(dir, "templates", "go.mod"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			want: "go.mod",
		},
		"no sparks-core module": {
			seed: func(t *testing.T, dir string) {
				if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			want: "holds no module under",
		},
	} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			sibling := filepath.Join(parent, "sparks-core", "templates")
			if err := os.MkdirAll(sibling, 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(sibling, "go.mod"), module)
			dir := filepath.Join(parent, "named")
			tc.seed(t, dir)
			t.Setenv("SPARKWING_SPARKS_CORE_DIR", dir)
			core, err := discoverSparksCore(filepath.Join(parent, "sparkwing"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("modules = %v, error = %v; want an error naming %q", core, err, tc.want)
			}
		})
	}
}

func TestReadGoEnvReportsAFailedGoCommand(t *testing.T) {
	ctx := newTestContext(t)
	fakeCommand(t, "go", "echo 'toolchain is broken' >&2\nexit 1\n")
	if env, err := readGoEnv(ctx); err == nil || !strings.Contains(err.Error(), "toolchain is broken") {
		t.Fatalf("env = %v, error = %v; want the go command's own error", env, err)
	}
}

func fakeCommand(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
