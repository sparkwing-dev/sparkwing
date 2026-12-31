package jobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/modfile"

	templates "github.com/sparkwing-dev/sparks-core/templates"
	"github.com/sparkwing-dev/sparkwing/pkg/scaffold"
	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

var templateVerifyGroup = sparkwing.NewConcurrencyGroup("template-verify", sparkwing.ConcurrencyLimit{
	Capacity: 4,
	Scope:    sparkwing.ScopeRun,
	OnLimit:  sparkwing.Queue,
})

const templateVerifyMinFreeDisk = uint64(10 << 30)

type TemplateVerifySummary struct {
	Total int    `json:"total"`
	Only  string `json:"only,omitempty"`
}

type verifyEnv struct {
	CLI       string                        `json:"cli"`
	Templates map[string]templates.Template `json:"templates"`

	Root       string            `json:"root"`
	StateHome  string            `json:"state_home"`
	SparksCore map[string]string `json:"sparks_core"`

	GoEnv map[string]string `json:"go_env"`

	Proof proofEnv `json:"proof"`
}

// TemplateVerifyArgs are the flags `sparkwing run template-verify` accepts.
type TemplateVerifyArgs struct {
	Only       string `flag:"only" desc:"Verify one named template instead of the whole registry (author check only)."`
	Exhaustive bool   `flag:"exhaustive" desc:"Verify every template even when a recorded proof covers its inputs."`
}

var (
	templateVerifyLockOnce sync.Once
	templateVerifyLockErr  error
	templateVerifyLockFile *os.File
)

type TemplateVerify struct{ sparkwing.Base }

func (TemplateVerify) ShortHelp() string {
	return "Scaffold, compile, lint, explain (and run) every sparks-core template"
}

func (TemplateVerify) Help() string {
	return "Builds the sparkwing CLI from the working tree, then fans out one job per sparks-core registry template. Each job scaffolds the template into a throwaway repo using the manifest's verify_params, then runs `go build ./...`, `sparkwing pipeline lint`, and `sparkwing pipeline plan --pipeline <name>`. Template text and verification manifests are rendered from the local sparks-core checkout, and its blocks are used for compilation (discovered via SPARKWING_SPARKS_CORE_DIR, the repo go.work, or a sibling ../sparks-core) so a template can be verified against unreleased text and library APIs it co-develops with, and every scaffold's sparkwing SDK is replaced with the working tree so the release being cut is what gets verified (and so a runs-store schema bump cannot strand a released-SDK scaffold on the tree-migrated verify state home). Templates tagged verify: runnable also run end-to-end against a synthesized fixture (a go module, a Dockerfile, a Node package, a Python package, or an ephemeral Postgres whose DSN is injected as a masked secret for the run); verify: dry-runnable templates run the same way with --dry-run so the engine seals dry-run mode and cloud mutations echo instead of executing. Skipped dry-run jobs or steps are reported as partial verification and never record a reusable proof. Unused failure recovery after a successful parent does not count as skipped work. When a fixture's toolchain or any command in the manifest's verify_tools is missing on the host (Docker daemon, node/npm, python3, migrate, pg_dump, ...) the run step is skipped, not failed, so the gate stays green. Run this check explicitly with `sparkwing run template-verify`. The build-cli annotation names the selected template source. The selected registry generates the verification jobs, including newly added local templates. A template whose proof inputs are unchanged since a recorded pass is reused instead of re-verified: the digest covers the template's registry files, its verification manifest fields, the exact working state of the sparkwing and sparks-core checkouts (which is what pins the SDK, the CLI, and this verifier), the Go toolchain, and the identity of every host tool the template needs. Reuse is refused whenever any of those cannot be established, including when no local sparks-core checkout pins the module versions a scaffold resolves. Pass --only NAME for a single-template author check; its summary names the selection and does not verify the whole registry. Pass --exhaustive to ignore recorded proofs for the selected templates."
}

func (TemplateVerify) Examples() []sparkwing.Example {
	return []sparkwing.Example{
		{Comment: "Verify the whole template registry", Command: "sparkwing run template-verify"},
		{Comment: "Inspect the template verification pipeline", Command: "sparkwing pipeline plan --pipeline template-verify"},
		{Comment: "Verify one template while editing it", Command: "sparkwing run template-verify -- --only lint-test-go"},
		{Comment: "Re-verify every template, ignoring recorded proofs", Command: "sparkwing run template-verify -- --exhaustive"},
	}
}

func (TemplateVerify) Plan(_ context.Context, plan *sparkwing.Plan, in TemplateVerifyArgs, _ sparkwing.RunContext) error {
	build := sparkwing.Job(plan, "build-cli", &buildVerifyCLIJob{Exhaustive: in.Exhaustive})
	envRef := sparkwing.RefTo[verifyEnv](build)
	generated := build.Generate(generateTemplateVerifications(envRef, in.Only))
	sparkwing.Job(plan, "summary", &templateVerifyGate{Env: envRef, Only: in.Only}).Needs(build).NeedsGenerated(generated).Inline()
	return nil
}

func generateTemplateVerifications(envRef sparkwing.Ref[verifyEnv], only string) sparkwing.GenerateFn {
	return func(ctx context.Context, plan *sparkwing.Plan) error {
		registry := envRef.Get(ctx).Templates
		if len(registry) == 0 {
			return errors.New("template-verify: selected registry is empty")
		}
		names := slices.Sorted(maps.Keys(registry))
		if only != "" {
			if _, ok := registry[only]; !ok {
				return fmt.Errorf("template-verify: unknown template %q", only)
			}
			names = []string{only}
		}
		for _, name := range names {
			sparkwing.Job(plan, "verify-"+name, verifyTemplateFn(registry[name].Manifest, envRef)).Concurrency(templateVerifyGroup)
		}
		return nil
	}
}

type buildVerifyCLIJob struct {
	sparkwing.Base
	sparkwing.Produces[verifyEnv]

	Exhaustive bool
}

func (j *buildVerifyCLIJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	return sparkwing.Step(w, "run", j.run), nil
}

func (j *buildVerifyCLIJob) run(ctx context.Context) (verifyEnv, error) {
	root := sparkwing.WorkDir()
	if root == "" {
		return verifyEnv{}, errors.New("template-verify: sparkwing.WorkDir() is empty")
	}
	if err := acquireTemplateVerifyLock(os.TempDir()); err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: acquire scratch ownership: %w", err)
	}
	if err := cleanupTemplateScratch(os.TempDir()); err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: reclaim stale scratch: %w", err)
	}
	free, err := availableTemplateVerifyDisk(os.TempDir())
	if err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: measure scratch capacity: %w", err)
	}
	if err := requireTemplateVerifyDisk(free); err != nil {
		return verifyEnv{}, err
	}
	dir, err := os.MkdirTemp("", "sparkwing-template-verify-cli-*")
	if err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: temp dir: %w", err)
	}
	bin := templateVerifyCLIPath(dir, runtime.GOOS)
	if _, err := sparkwing.Exec(ctx, "go", "build", "-o", bin, "./cmd/sparkwing").Dir(root).Run(); err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: build CLI: %w", err)
	}
	goEnv, err := readGoEnv(ctx)
	if err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: %w", err)
	}
	core, err := discoverSparksCore(root)
	if err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: %w", err)
	}
	rendered, source, err := renderVerifyTemplates(ctx, root, dir, core)
	if err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: render templates: %w", err)
	}
	if len(core) > 0 {
		sparkwing.Annotate(ctx, sparkwing.Annotation{Message: fmt.Sprintf("built CLI; template source: %s; sparks-core checkout with %d modules", source, len(core))})
	} else {
		sparkwing.Annotate(ctx, sparkwing.Annotation{Message: "built CLI; template source: " + source + "; no local sparks-core checkout (using published modules)"})
	}
	proof := resolveProofEnv(ctx, root, core, j.Exhaustive)
	if proof.Reusable {
		sparkwing.Annotate(ctx, sparkwing.Annotation{Message: "proof inputs digested; templates whose inputs are unchanged reuse a recorded proof"})
	} else {
		sparkwing.Info(ctx, "verifying every template: %s", proof.Reason)
	}
	stateHome := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateHome, 0o700); err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: create state home: %w", err)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: generate secrets key: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stateHome, "secrets.key"), key, 0o600); err != nil {
		return verifyEnv{}, fmt.Errorf("template-verify: write secrets key: %w", err)
	}
	return verifyEnv{
		CLI:        bin,
		Templates:  rendered,
		Root:       root,
		StateHome:  stateHome,
		SparksCore: core,
		GoEnv:      goEnv,
		Proof:      proof,
	}, nil
}

func renderVerifyTemplates(ctx context.Context, root, scratch string, core map[string]string) (map[string]templates.Template, string, error) {
	raw, err := os.ReadFile(filepath.Join(root, ".sparkwing", "go.mod"))
	if err != nil {
		return nil, "", err
	}
	module, err := modfile.Parse("go.mod", raw, nil)
	if err != nil {
		return nil, "", err
	}
	const templateModule = "github.com/sparkwing-dev/sparks-core/templates"
	version := ""
	for _, req := range module.Require {
		if req.Mod.Path == templateModule {
			version = req.Mod.Version
		}
	}
	if version == "" {
		return nil, "", errors.New("pipeline module has no templates requirement")
	}
	source := templateModule + "@" + version
	manifest := fmt.Sprintf("module template-render\n\ngo %s\n\nrequire %s %s\n", module.Go.Version, templateModule, version)
	if local := core[templateModule]; local != "" {
		source = local
		manifest += fmt.Sprintf("\nreplace %s => %q\n", templateModule, local)
	}
	dir := filepath.Join(scratch, "template-render")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	helper, err := os.ReadFile(filepath.Join(root, ".sparkwing", "template-render", "main.go"))
	if err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), helper, 0o600); err != nil { // #nosec G703 -- safety: scratch is private MkdirTemp output and the renderer filename is fixed.
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(manifest), 0o600); err != nil { // #nosec G703 -- safety: scratch is private MkdirTemp output and the renderer filename is fixed.
		return nil, "", err
	}
	res, err := sparkwing.Exec(ctx, "go", "run", "-p", "1", "-mod=mod", ".").Dir(dir).Env("GOWORK", "off").Capture()
	if err != nil {
		return nil, "", err
	}
	var rendered map[string]templates.Template
	if err := json.Unmarshal([]byte(res.Stdout), &rendered); err != nil {
		return nil, "", err
	}
	return rendered, source, nil
}

func templateVerifyCLIPath(dir, goos string) string {
	name := "sparkwing"
	if goos == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name)
}

func acquireTemplateVerifyLock(root string) error {
	templateVerifyLockOnce.Do(func() {
		path := filepath.Join(root, "sparkwing-template-verify.lock")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			templateVerifyLockErr = err
			return
		}
		if err := lockExclusiveFile(f); err != nil {
			_ = f.Close()
			templateVerifyLockErr = err
			return
		}
		templateVerifyLockFile = f
	})
	return templateVerifyLockErr
}

func cleanupTemplateScratch(root string) error {
	for _, pattern := range []string{"sparkwing-tv-*", "sparkwing-template-verify-cli-*"} {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			return err
		}
		for _, path := range matches {
			if err := os.RemoveAll(path); err != nil {
				return fmt.Errorf("remove %s: %w", filepath.Base(path), err)
			}
		}
	}
	return nil
}

func requireTemplateVerifyDisk(free uint64) error {
	if free < templateVerifyMinFreeDisk {
		return fmt.Errorf("template-verify: scratch filesystem has %.1f GiB free; at least 10 GiB is required before compiling templates",
			float64(free)/(1<<30))
	}
	return nil
}

func readGoEnv(ctx context.Context) (map[string]string, error) {
	keys := []string{"GOCACHE", "GOMODCACHE", "GOPATH"}
	res, err := sparkwing.Exec(ctx, "go", append([]string{"env"}, keys...)...).Capture()
	if err != nil {
		return nil, fmt.Errorf("read the Go cache locations: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	out := map[string]string{}
	for i, k := range keys {
		if i < len(lines) {
			if v := strings.TrimSpace(lines[i]); v != "" {
				out[k] = v
			}
		}
	}
	return out, nil
}

type templateVerifyGate struct {
	sparkwing.Base
	sparkwing.Produces[TemplateVerifySummary]
	Env  sparkwing.Ref[verifyEnv]
	Only string
}

func (j *templateVerifyGate) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	return sparkwing.Step(w, "run", func(ctx context.Context) (TemplateVerifySummary, error) {
		s := TemplateVerifySummary{Total: len(j.Env.Get(ctx).Templates), Only: j.Only}
		message := fmt.Sprintf("verified %d templates", s.Total)
		if s.Only != "" {
			s.Total = 1
			message = fmt.Sprintf("verified template %s (author check; full registry not verified)", s.Only)
		}
		sparkwing.Annotate(ctx, sparkwing.Annotation{Message: message})
		return s, nil
	}), nil
}

func verifyTemplateFn(m templates.Manifest, envRef sparkwing.Ref[verifyEnv]) func(context.Context) error {
	return func(ctx context.Context) error {
		env := envRef.Get(ctx)
		digest, dir, reuse := reusableProof(ctx, env.Proof, m)
		if reuse {
			sparkwing.Annotate(ctx, sparkwing.Annotation{Message: fmt.Sprintf("%s: reused a recorded proof; every input digest matched", m.Name)})
			return nil
		}
		outcome, err := verifyTemplate(ctx, m, env)
		if err != nil {
			return err
		}
		recordVerification(ctx, dir, digest, m.Name, outcome)
		return nil
	}
}

// safety: skipped execution is partial verification and cannot prove a later run.
func recordVerification(ctx context.Context, dir, digest, name string, outcome templateOutcome) {
	if digest == "" {
		return
	}
	if outcome.Skipped {
		sparkwing.Info(ctx, "%s: proof not recorded because verification was partial (%s); the next run verifies it again",
			name, outcome.SkipReason)
		return
	}
	if err := recordProof(dir, digest, proofRecord{Template: name, Tier: outcome.Tier, RanRunStep: outcome.RanRunStep}); err != nil {
		sparkwing.Info(ctx, "%s: proof not recorded, so the next run verifies again: %v", name, err)
	}
}

// safety: Skipped includes partial execution so it cannot become a reusable proof.
type templateOutcome struct {
	Tier       string
	RanRunStep bool
	Skipped    bool
	SkipReason string
}

// safety: every failure to establish an input returns no reuse and no digest,
// so a template whose inputs cannot be pinned down is verified again and its
// pass is not recorded against a digest that does not describe it.
func reusableProof(ctx context.Context, env proofEnv, m templates.Manifest) (digest, dir string, reuse bool) {
	if !env.Reusable {
		return "", "", false
	}
	dir, err := proofDir()
	if err != nil {
		return "", "", false
	}
	digest, err = templateProofDigest(ctx, env, m)
	if err != nil {
		sparkwing.Info(ctx, "%s: verifying again, no digest: %v", m.Name, err)
		return "", "", false
	}
	return digest, dir, proofRecorded(dir, digest)
}

func verifyTemplate(ctx context.Context, m templates.Manifest, env verifyEnv) (templateOutcome, error) {
	out := templateOutcome{Tier: m.Tier()}
	bin := env.CLI
	scratch, err := os.MkdirTemp("", "sparkwing-tv-"+m.Name+"-*")
	if err != nil {
		return out, fmt.Errorf("%s: temp dir: %w", m.Name, err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()

	if err := scaffoldExample(ctx, bin, scratch, m, env.Root, env.Templates[m.Name].Body); err != nil {
		return out, fmt.Errorf("%s: scaffold: %w", m.Name, err)
	}

	dotSparkwing := filepath.Join(scratch, ".sparkwing")
	if err := normalizeVerifyModulePath(dotSparkwing, m.Name); err != nil {
		return out, fmt.Errorf("%s: normalize module path: %w", m.Name, err)
	}
	if err := pinLocalSparksCore(ctx, dotSparkwing, env.SparksCore); err != nil {
		return out, fmt.Errorf("%s: pin sparks-core: %w", m.Name, err)
	}
	if _, err := sparkwing.Exec(ctx, "go", "build", "./...").Dir(dotSparkwing).Env("GOWORK", "off").Run(); err != nil {
		return out, fmt.Errorf("%s: go build: %w", m.Name, err)
	}
	if err := gitInitFixture(ctx, scratch); err != nil {
		return out, fmt.Errorf("%s: source fixture: %w", m.Name, err)
	}
	if _, err := sparkwing.Exec(ctx, bin, "-C", scratch, "pipeline", "lint", "--pipeline", m.Name).Run(); err != nil {
		return out, fmt.Errorf("%s: lint: %w", m.Name, err)
	}
	if _, err := sparkwing.Exec(ctx, bin, "pipeline", "plan", "--pipeline", m.Name).Dir(scratch).Run(); err != nil {
		return out, fmt.Errorf("%s: explain: %w", m.Name, err)
	}

	switch m.Tier() {
	case templates.VerifyCompileOnly:
		sparkwing.Annotate(ctx, sparkwing.Annotation{Message: fmt.Sprintf("%s: compiled + linted + explained (compile-only)", m.Name)})
		return out, nil
	case templates.VerifyRunnable, templates.VerifyDryRunnable:
		if ready, missing := runToolchainReady(ctx, m); !ready {
			sparkwing.Info(ctx, "%s: run SKIPPED -- %s not available on host; keeping gate green (compiled + linted + explained only)", m.Name, missing)
			sparkwing.Annotate(ctx, sparkwing.Annotation{Message: fmt.Sprintf("%s: compiled + linted + explained; run skipped (%s unavailable)", m.Name, missing)})
			out.Skipped, out.SkipReason = true, missing
			return out, nil
		}
		cleanup, runEnv, err := provisionFixture(ctx, scratch, m, env)
		if err != nil {
			return out, fmt.Errorf("%s: fixture: %w", m.Name, err)
		}
		defer cleanup()
		args := []string{"run", m.Name}
		mode := "ran green"
		handlePath := filepath.Join(scratch, "verify-run.json")
		if m.Tier() == templates.VerifyDryRunnable {
			args = append(args, "--dry-run", "--run-handle-file", handlePath)
			mode = "ran green (dry-run)"
		}
		runCmd := sparkwing.Exec(ctx, bin, args...).Dir(scratch)
		for name, value := range templateRunAdmissionEnv(env.StateHome) {
			runCmd = runCmd.Env(name, value)
		}
		for _, k := range sortedKeys(runEnv) {
			runCmd = runCmd.Env(k, runEnv[k])
		}
		if _, err := runCmd.Run(); err != nil {
			return out, fmt.Errorf("%s: run: %w", m.Name, err)
		}
		if m.Tier() == templates.VerifyDryRunnable {
			out, err = readTemplateDryRunOutcome(ctx, bin, scratch, env.StateHome, handlePath)
			if err != nil {
				return out, fmt.Errorf("%s: dry-run evidence: %w", m.Name, err)
			}
			if out.Skipped {
				mode = "partial verification (" + out.SkipReason + ")"
			}
		} else {
			out.RanRunStep = true
		}
		sparkwing.Annotate(ctx, sparkwing.Annotation{Message: fmt.Sprintf("%s: compiled + linted + explained + %s", m.Name, mode)})
		return out, nil
	default:
		return out, fmt.Errorf("%s: unknown verify tier %q", m.Name, m.Tier())
	}
}

func readTemplateDryRunOutcome(ctx context.Context, bin, scratch, stateHome, handlePath string) (templateOutcome, error) {
	out := templateOutcome{Tier: templates.VerifyDryRunnable}
	raw, err := os.ReadFile(handlePath)
	if err != nil {
		return out, err
	}
	var handle struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(raw, &handle); err != nil {
		return out, err
	}
	if handle.RunID == "" {
		return out, errors.New("run handle has no run ID")
	}
	result, err := sparkwing.Exec(ctx, bin, "runs", "status", "--run", handle.RunID, "--profile=", "--steps", "-o", "json").
		Dir(scratch).Env("SPARKWING_HOME", stateHome).Capture()
	if err != nil {
		return out, err
	}
	return classifyTemplateDryRun(handle.RunID, result.Stdout)
}

func classifyTemplateDryRun(runID, raw string) (templateOutcome, error) {
	out := templateOutcome{Tier: templates.VerifyDryRunnable}
	type result struct {
		Status       string `json:"status"`
		Outcome      string `json:"outcome"`
		Reason       string `json:"reason"`
		StatusDetail string `json:"status_detail"`
		OnFailureOf  string `json:"on_failure_of"`
	}
	var detail struct {
		ID     string   `json:"id"`
		Status string   `json:"status"`
		Jobs   []result `json:"jobs"`
		Steps  []result `json:"steps"`
	}
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		return out, err
	}
	if runID == "" || detail.ID != runID || detail.Status != "dry_run" {
		return out, fmt.Errorf("run %q has no completed dry run: status reports run %q as %q", runID, detail.ID, detail.Status)
	}
	rows := append([]result{}, detail.Steps...)
	for _, job := range detail.Jobs {
		if job.OnFailureOf != "" && job.Outcome == "skipped" && job.Reason == "parent_did_not_fail" {
			continue
		}
		rows = append(rows, job)
	}
	allSucceeded := true
	// safety: the public step view omits skip reasons, so every skipped step is partial evidence.
	for _, r := range rows {
		if r.Status == "skipped" || r.Outcome == "skipped" || strings.Contains(r.Reason+r.StatusDetail, "no_dry_run_defined") {
			out.Skipped, out.SkipReason = true, "dry-run jobs or steps skipped"
			return out, nil
		}
		allSucceeded = allSucceeded && r.Outcome == "success"
	}
	if !allSucceeded || len(detail.Jobs) == 0 || len(detail.Steps) == 0 {
		return out, errors.New("missing successful dry-run job or step evidence")
	}
	out.RanRunStep = true
	return out, nil
}

func templateRunAdmissionEnv(stateHome string) map[string]string {
	return map[string]string{
		"SPARKWING_HOME":             stateHome,
		"SPARKWING_SECRETS_KEY_FILE": filepath.Join(stateHome, "secrets.key"),
	}
}

func normalizeVerifyModulePath(dotSparkwing, templateName string) error {
	path := filepath.Join(dotSparkwing, "go.mod")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	found := false
	oldModule := ""
	newModule := "example.com/sparkwing/verify/" + templateName + "/pipelines"
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "module ") {
			oldModule = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "module "))
			lines[i] = "module " + newModule
			found = true
			break
		}
	}
	if !found {
		return errors.New("go.mod has no module directive")
	}
	// #nosec G703 -- a pipeline job writing under the repository it runs in
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		return err
	}
	return filepath.Walk(dotSparkwing, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		// #nosec G122 -- a TOCTOU swap here needs write access to the checkout this build-time job already trusts
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		updated := bytes.ReplaceAll(data, []byte(oldModule+"/"), []byte(newModule+"/"))
		if bytes.Equal(data, updated) {
			return nil
		}
		// #nosec G122,G703 -- a TOCTOU swap needs write access to the checkout this build-time job already trusts
		return os.WriteFile(path, updated, info.Mode())
	})
}

// safety: `pipeline new` builds the repository the example has to compile in;
// the example rendered with its verify parameters then replaces the job file.
func scaffoldExample(ctx context.Context, bin, scratch string, m templates.Manifest, sdkRoot, body string) error {
	directory := filepath.Join(scratch, ".sparkwing")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	module := fmt.Sprintf("module sparkwing-pipelines\n\ngo 1.25.0\n\nrequire github.com/sparkwing-dev/sparkwing/sparkwing %s\n\nreplace github.com/sparkwing-dev/sparkwing => %q\nreplace github.com/sparkwing-dev/sparkwing/sparkwing => %q\n", scaffold.FallbackSDKVersion, sdkRoot, filepath.Join(sdkRoot, "sparkwing"))
	if err := os.WriteFile(filepath.Join(directory, "go.mod"), []byte(module), 0o644); err != nil {
		return err
	}

	if _, err := sparkwing.Exec(ctx, bin, "-C", scratch, "pipeline", "new", "--pipeline", m.Name, "--template", "minimal").Run(); err != nil {
		return err
	}
	jobs, err := filepath.Glob(filepath.Join(scratch, ".sparkwing", "jobs", "*.go"))
	if err != nil {
		return err
	}
	if len(jobs) != 1 {
		return fmt.Errorf("pipeline new wrote %d job files, want 1", len(jobs))
	}
	if err := os.WriteFile(jobs[0], []byte(body), 0o644); err != nil {
		return err
	}
	config := fmt.Sprintf("pipelines:\n  - name: %q\n    entrypoint: %q\n", m.Name, m.Name)
	return os.WriteFile(filepath.Join(directory, "sparkwing.yaml"), []byte(config), 0o644)
}

func pinLocalSparksCore(ctx context.Context, dotSparkwing string, core map[string]string) error {
	if len(core) == 0 {
		return nil
	}
	path := filepath.Join(dotSparkwing, "go.mod")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.Write(body)
	if len(body) > 0 && body[len(body)-1] != '\n' {
		b.WriteByte('\n')
	}
	for _, mp := range sortedKeys(core) {
		fmt.Fprintf(&b, "\nreplace %s => %s\n", mp, modfile.AutoQuote(core[mp]))
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return err
	}
	if _, err := sparkwing.Exec(ctx, "go", "mod", "tidy").Dir(dotSparkwing).Env("GOWORK", "off").Run(); err != nil {
		return fmt.Errorf("go mod tidy: %w", err)
	}
	return nil
}

var goModModuleRe = regexp.MustCompile(`(?m)^module[\t ]+(\S+)`)

func discoverSparksCore(repoRoot string) (map[string]string, error) {
	root, err := sparksCoreRoot(repoRoot)
	if err != nil || root == "" {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("list the sparks-core checkout: %w", err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read a sparks-core module: %w", err)
		}
		match := goModModuleRe.FindSubmatch(raw)
		if match == nil {
			continue
		}
		mp := string(match[1])
		if strings.HasPrefix(mp, "github.com/sparkwing-dev/sparks-core/") {
			out[mp] = dir
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the sparks-core checkout %s holds no module under github.com/sparkwing-dev/sparks-core/; "+
			"point SPARKWING_SPARKS_CORE_DIR at a full checkout or move that directory aside", root)
	}
	return out, nil
}

func sparksCoreRoot(repoRoot string) (string, error) {
	if env := strings.TrimSpace(os.Getenv("SPARKWING_SPARKS_CORE_DIR")); env != "" {
		if !isDir(env) {
			return "", fmt.Errorf("SPARKWING_SPARKS_CORE_DIR=%q is not a directory", env)
		}
		return env, nil
	}
	if r := sparksCoreRootFromGoWork(repoRoot); r != "" {
		return r, nil
	}
	sibling := filepath.Join(filepath.Dir(repoRoot), "sparks-core")
	if isDir(filepath.Join(sibling, "templates")) {
		return sibling, nil
	}
	return "", nil
}

func sparksCoreRootFromGoWork(repoRoot string) string {
	raw, err := os.ReadFile(filepath.Join(repoRoot, "go.work"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "use")
		line = strings.Trim(strings.TrimSpace(line), "()")
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "sparks-core") {
			continue
		}
		if filepath.Base(line) != "templates" {
			continue
		}
		p := line
		if !filepath.IsAbs(p) {
			p = filepath.Join(repoRoot, p)
		}
		root := filepath.Dir(p)
		if isDir(root) {
			return root
		}
	}
	return ""
}

func isDir(p string) bool {
	// #nosec G703 -- a pipeline job stating paths under the repository it runs in
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func runToolchainReady(ctx context.Context, m templates.Manifest) (bool, string) {
	if ok, missing := fixtureToolchainReady(ctx, m.Fixture()); !ok {
		return false, missing
	}
	for _, tool := range m.VerifyTools {
		if tool == "docker" {
			if !dockerAvailable(ctx) {
				return false, "docker daemon"
			}
			continue
		}
		if _, err := exec.LookPath(tool); err != nil {
			return false, tool
		}
	}
	return true, ""
}

func fixtureToolchainReady(ctx context.Context, fixture string) (bool, string) {
	switch fixture {
	case templates.FixtureDocker, templates.FixturePostgres:
		if !dockerAvailable(ctx) {
			return false, "docker daemon"
		}
	case templates.FixtureNodeModule:
		for _, tool := range []string{"node", "npm"} {
			if _, err := exec.LookPath(tool); err != nil {
				return false, tool
			}
		}
	case templates.FixturePythonModule:
		if _, err := exec.LookPath("python3"); err != nil {
			return false, "python3"
		}
	}
	return true, ""
}

func dockerAvailable(ctx context.Context) bool {
	_, err := sparkwing.Exec(ctx, "docker", "info").Capture()
	return err == nil
}

func gitInitFixture(ctx context.Context, root string) error {
	ident := []string{"-c", "user.email=verify@sparkwing.invalid", "-c", "user.name=template-verify"}
	for _, args := range [][]string{
		{"init", "--quiet"},
		append(append([]string{}, ident...), "add", "-A"),
		append(append([]string{}, ident...), "commit", "--allow-empty", "--quiet", "-m", "fixture"),
	} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %w: %s", args, err, out)
		}
	}
	return nil
}

func seedFixture(root, fixture string) error {
	switch fixture {
	case templates.FixtureNone, "":
		return nil
	case templates.FixtureGoModule:
		return seedGoModule(root)
	case templates.FixtureDocker:
		if err := seedGoModule(root); err != nil {
			return err
		}
		return seedDocker(root)
	case templates.FixtureNodeModule:
		return seedNodeModule(root)
	case templates.FixturePythonModule:
		return seedPythonModule(root)
	default:
		return fmt.Errorf("unknown fixture %q", fixture)
	}
}

func seedGoModule(root string) error {
	files := map[string]string{
		"go.mod":       "module verifyfixture\n\ngo 1.26\n",
		"main.go":      "package main\n\nfunc main() {}\n\n// Sum returns the total of nums.\nfunc Sum(nums ...int) int {\n\ttotal := 0\n\tfor _, n := range nums {\n\t\ttotal += n\n\t}\n\treturn total\n}\n",
		"main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) {\n\tif got := Sum(1, 2, 3); got != 6 {\n\t\tt.Fatalf(\"Sum = %d, want 6\", got)\n\t}\n}\n",
		filepath.Join("integration", "integration_test.go"): "package integration\n\nimport \"testing\"\n\nfunc TestIntegration(t *testing.T) {}\n",
	}
	return writeFixtureFiles(root, files)
}

func provisionFixture(ctx context.Context, scratch string, m templates.Manifest, env verifyEnv) (func(), map[string]string, error) {
	noop := func() {}
	if m.Fixture() != templates.FixturePostgres {
		if err := seedFixture(scratch, m.Fixture()); err != nil {
			return noop, nil, err
		}
		return noop, nil, gitInitFixture(ctx, scratch)
	}
	if err := seedGoModule(scratch); err != nil {
		return noop, nil, err
	}
	migrationsDir := valueOr(m.VerifyParams["migrations-dir"], "db/migrations")
	if err := seedMigrations(scratch, migrationsDir); err != nil {
		return noop, nil, err
	}
	if err := gitInitFixture(ctx, scratch); err != nil {
		return noop, nil, err
	}
	dsn, cleanup, err := startEphemeralPostgres(ctx)
	if err != nil {
		return noop, nil, err
	}
	secretName := valueOr(m.VerifyParams["dsn-secret"], "DATABASE_URL")
	runEnv := templateSecretsEnv(env.StateHome, filepath.Join(scratch, "home"))
	set := sparkwing.Exec(ctx, env.CLI, "secrets", "set", "--name", secretName, "--value", dsn)
	for _, k := range sortedKeys(runEnv) {
		set = set.Env(k, runEnv[k])
	}
	if _, err := set.Run(); err != nil {
		cleanup()
		return noop, nil, fmt.Errorf("store %s: %w", secretName, err)
	}
	for k, v := range env.GoEnv {
		runEnv[k] = v
	}
	return cleanup, runEnv, nil
}

func valueOr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func seedMigrations(root, dir string) error {
	files := map[string]string{
		filepath.Join(dir, "0001_init.up.sql"):   "CREATE TABLE verify_fixture (id integer PRIMARY KEY);\n",
		filepath.Join(dir, "0001_init.down.sql"): "DROP TABLE verify_fixture;\n",
	}
	return writeFixtureFiles(root, files)
}

func startEphemeralPostgres(ctx context.Context) (string, func(), error) {
	port, err := freeTCPPort()
	if err != nil {
		return "", nil, fmt.Errorf("pick free port: %w", err)
	}
	name := fmt.Sprintf("sparkwing-tv-pg-%d", time.Now().UnixNano())
	if _, err := sparkwing.Exec(ctx, "docker", "run", "-d", "--name", name,
		"-e", "POSTGRES_PASSWORD=postgres",
		"-p", fmt.Sprintf("127.0.0.1:%d:5432", port),
		templatePostgresImage).Capture(); err != nil {
		return "", nil, fmt.Errorf("start postgres: %w", err)
	}
	// safety: cleanup must outlive a cancelled run, and WithoutCancel keeps the
	// logger and the node identity that Background would drop.
	cleanupCtx := context.WithoutCancel(ctx)
	cleanup := func() {
		if _, err := sparkwing.Exec(cleanupCtx, "docker", "rm", "-f", name).Capture(); err != nil {
			sparkwing.Warn(cleanupCtx, "remove postgres container %s: %v", name, err)
		}
	}
	if err := waitPostgresReady(ctx, name); err != nil {
		cleanup()
		return "", nil, err
	}
	dsn := fmt.Sprintf("postgres://postgres:postgres@127.0.0.1:%d/postgres?sslmode=disable", port)
	return dsn, cleanup, nil
}

func waitPostgresReady(ctx context.Context, container string) error {
	deadline := time.Now().Add(90 * time.Second)
	for {
		if _, err := sparkwing.Exec(ctx, "docker", "exec", container, "pg_isready", "-U", "postgres").Capture(); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("postgres container %s not ready within 90s", container)
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func freeTCPPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// safety: the key file sits in the state home every template's run shares, so
// each template's secret is sealed under one key, and a later template is not
// refused a key for finding an earlier one's sealed rows.
func templateSecretsEnv(stateHome, home string) map[string]string {
	return map[string]string{
		"HOME":                       home,
		"SPARKWING_HOME":             stateHome,
		"SPARKWING_SECRETS_KEY_FILE": filepath.Join(stateHome, "secrets.key"),
	}
}

func seedDocker(root string) error {
	files := map[string]string{
		"Dockerfile":    "FROM " + templateDockerBase + "\nCMD [\"true\"]\n",
		".dockerignore": ".sparkwing\ndist\n",
	}
	return writeFixtureFiles(root, files)
}

func seedNodeModule(root string) error {
	files := map[string]string{
		"package.json": `{
  "name": "verify-fixture",
  "version": "0.0.0",
  "private": true,
  "scripts": {
    "build": "node -e \"process.exit(0)\"",
    "lint": "node -e \"process.exit(0)\"",
    "typecheck": "node -e \"process.exit(0)\"",
    "test": "node --test"
  }
}
`,
		"package-lock.json": `{
  "name": "verify-fixture",
  "version": "0.0.0",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": { "name": "verify-fixture", "version": "0.0.0" }
  }
}
`,
		filepath.Join("test", "smoke.test.js"): "const { test } = require(\"node:test\");\n\ntest(\"fixture smoke\", () => {});\n",
	}
	return writeFixtureFiles(root, files)
}

func seedPythonModule(root string) error {
	files := map[string]string{
		"pyproject.toml": "[project]\nname = \"verify-fixture\"\nversion = \"0.0.0\"\n",
		filepath.Join("verify_fixture", "__init__.py"): "",
		"test_smoke.py": "import unittest\n\n\nclass SmokeTest(unittest.TestCase):\n    def test_ok(self) -> None:\n        self.assertTrue(True)\n",
	}
	return writeFixtureFiles(root, files)
}

func writeFixtureFiles(root string, files map[string]string) error {
	for rel, body := range files {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	sparkwing.Register[TemplateVerifyArgs]("TemplateVerify", func() sparkwing.Pipeline[TemplateVerifyArgs] { return &TemplateVerify{} })
}
