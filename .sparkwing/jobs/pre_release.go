package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/mod/modfile"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

const (
	markdownlintCommand = "npx --yes markdownlint-cli2@0.23.2"
	actionlintCommand   = "go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12"
	// safety: the hosted job keeps ten minutes for setup and diagnostics after this node ends.
	preReleaseRunTimeout = 120 * time.Minute
	// safety: no --target-seconds, so a loaded builder records a slow
	// measurement instead of reddening the release lane.
	installToGreenCommand = "bash bin/install-to-green.sh --build --output json"
	// safety: the harness reserves this status for a module proxy it could
	// not reach, which measured nothing and is not a release defect.
	installToGreenUnavailable = 75
)

func measureInstallToGreen(jobContext context.Context) (string, bool, error) {
	result, err := sparkwing.Bash(jobContext, installToGreenCommand).Run()
	return installToGreenOutcome(result.Stdout, err)
}

func installToGreenOutcome(stdout string, err error) (string, bool, error) {
	if err == nil {
		return strings.TrimSpace(stdout), true, nil
	}
	var execErr *sparkwing.ExecError
	if errors.As(err, &execErr) && execErr.ExitCode == installToGreenUnavailable {
		record := strings.TrimSpace(execErr.Stdout)
		if record == "" {
			record = strings.TrimSpace(execErr.Stderr)
		}
		return record, false, nil
	}
	return "", false, err
}

func runMarkdownlint(ctx context.Context) error {
	files, err := listNames(ctx, `ls-files -z -- '*.md'`)
	if err != nil {
		return err
	}
	var selected []string
	for _, file := range files {
		if (!strings.Contains(file, "/") || strings.HasPrefix(file, "docs/")) && filepath.Base(file) != "CHANGELOG.md" {
			selected = append(selected, ":"+file)
		}
	}
	for _, batch := range argBatches(selected) {
		if _, err := sparkwing.Bash(ctx, markdownlintCommand+" --no-globs "+shellQuoteAll(batch)).Run(); err != nil {
			return err
		}
	}
	return nil
}

func runActionlint(ctx context.Context) error {
	files, err := listNames(ctx, `ls-files -z -- '.github/workflows/*.yml' '.github/workflows/*.yaml'`)
	if err != nil {
		return err
	}
	for _, batch := range argBatches(files) {
		if _, err := sparkwing.Bash(ctx, actionlintCommand+" -- "+shellQuoteAll(batch)).Env("GOWORK", "auto").Run(); err != nil {
			return err
		}
	}
	return nil
}

func runReleaseBinaryVulnerabilityScan(jobContext context.Context) (resultErr error) {
	scanDirectory, err := os.MkdirTemp("", "sparkwing-release-vulnerability-*")
	if err != nil {
		return fmt.Errorf("create release vulnerability scan directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(scanDirectory); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("remove release vulnerability scan directory: %w", err))
		}
	}()

	for _, binary := range publicBinaries {
		artifact := filepath.Join(scanDirectory, binary)
		if _, err := sparkwing.Exec(jobContext, "go", "build", "-trimpath", "-o", artifact, "./cmd/"+binary).
			Env("GOWORK", "auto").Run(); err != nil {
			return fmt.Errorf("build release vulnerability artifact %s: %w", binary, err)
		}
		if _, err := sparkwing.Exec(jobContext, "bash", "bin/check-release-binary-vulnerabilities.sh", artifact).Run(); err != nil {
			return fmt.Errorf("scan release vulnerability artifact %s: %w", binary, err)
		}
	}
	return nil
}

type PreRelease struct {
	sparkwing.Base

	raceStorePart raceStorePart
}

type PreReleaseArgs struct {
	RaceStorePart string `flag:"race-store-part" desc:"Run part k of n of the race-store shards, as k/n; the parts together cover every test once. none runs no shard, for hosted CI, whose race-store lanes run every part with --start-at race-store --stop-at race-store. Default: every shard."`
	PlatformCells bool   `flag:"platform-cells" desc:"Also run the macos and windows cells as dispatched jobs requiring os=darwin and os=windows. Each waits for a matching runner, so trigger the run on a controller with those runners enrolled; a local run cannot place them."`
}

func (PreRelease) ShortHelp() string {
	return "Release-boundary checks: race, chaos, vulnerabilities, dependencies, public interfaces, and infrastructure"
}

func (PreRelease) Help() string {
	return "Run lint, race tests, Postgres tests, admission fault tests, vulnerability scans, " +
		"dependency checks, public interface checks, Terraform checks, and workflow checks. " +
		"Committed Go modules must use released dependencies; the pipeline module may replace " +
		"the Sparkwing module with its parent checkout. Keep Go workspace files untracked. " +
		"Published modules and generated init or template modules must use a minor-only or zero-patch Go floor. " +
		"On an attached branch, the gate updates a stale Sparkwing dependency pin, regenerates interface " +
		"snapshots, and commits those changes before the push. On a detached checkout, it leaves the pin " +
		"artifacts unchanged and reports stale versions. Run this release-boundary tier explicitly with " +
		"`sparkwing run pre-release`. Hosted CI runs it on every pull request and push to main, and nothing fires " +
		"it from a git hook. The broad " +
		"per-landing check is `gate`, and the source-policy check a commit passes is `pre-commit`."
}

func (PreRelease) Examples() []sparkwing.Example {
	return []sparkwing.Example{
		{Comment: "Run release checks", Command: "sparkwing run pre-release"},
	}
}

func (preRelease *PreRelease) Plan(_ context.Context, plan *sparkwing.Plan, in PreReleaseArgs, runContext sparkwing.RunContext) error {
	part, err := parseRaceStorePart(in.RaceStorePart)
	if err != nil {
		return err
	}
	preRelease.raceStorePart = part
	sparkwing.Job(plan, runContext.Pipeline, preRelease).Timeout(preReleaseRunTimeout)
	if in.PlatformCells {
		sparkwing.Job(plan, "macos", &MacOSVerify{}).Requires("os=darwin").Timeout(macosVerifyTimeout).Cores(4)
		sparkwing.Job(plan, "windows", &WindowsVerify{}).Requires("os=windows").Timeout(windowsVerifyTimeout).Cores(4)
	}
	return nil
}

type preReleaseCheck struct {
	id  string
	run func(context.Context) error
}

func (preRelease *PreRelease) Work(work *sparkwing.Work) (*sparkwing.WorkStep, error) {
	addPreReleaseChecks(work, preReleaseChecks(preRelease.raceStorePart))
	return nil, nil
}

func addPreReleaseChecks(work *sparkwing.Work, checks []preReleaseCheck) {
	var previous *sparkwing.WorkStep
	for _, check := range checks {
		step := sparkwing.Step(work, check.id, check.run).ContinueOnError()
		if previous != nil {
			step.Needs(previous)
		}
		previous = step
	}
}

func preReleaseChecks(part raceStorePart) []preReleaseCheck {
	return []preReleaseCheck{
		{id: "no-replace", run: checkNoReplaceDirectivesInCommittedGoMods},
		{id: "workspace-check", run: checkCommittedWorkspaceFiles},
		{id: "module-tidy", run: checkPreReleaseModuleTidy},
		{id: "sparkwing-pin", run: checkPreReleaseSparkwingPin},
		{id: "version-freshness", run: func(ctx context.Context) error {
			return CheckVersionsFreshness(ctx, sparkwing.WorkDir())
		}},
		{id: "go-directives", run: checkGoDirectives},
		{id: "pre-v1-policy", run: func(ctx context.Context) error {
			return CheckPreV1Policy(ctx, sparkwing.WorkDir())
		}},
		{id: "gofmt", run: checkPreReleaseGofmt},
		{id: "lint", run: runGolangciLint},
		{id: "race", run: preReleaseShell("go -C .sparkwing test -race ./...")},
		// safety: the gate defers this race suite to the release boundary.
		{id: "race-store", run: func(ctx context.Context) error {
			return runStoreRaceShards(ctx, part)
		}},
		{id: "store-postgres", run: checkPreReleaseStorePostgres},
		{id: "chaos", run: preReleaseShell("go test -count=1 -run TestChaos_CI ./internal/chaos")},
		{id: "release-vulnerability", run: runReleaseBinaryVulnerabilityScan},
		{id: "shell-portability", run: preReleaseShell("bash bin/check-shell-test.sh")},
		{id: "hosted-mutation-guard", run: preReleaseShell("bash bin/check-hosted-gate-clean-test.sh")},
		{id: "vulnerability-script", run: preReleaseShell("bash bin/check-release-binary-vulnerabilities-test.sh")},
		{id: "schema-parity-script", run: preReleaseShell("bash bin/check-release-schema-parity-test.sh")},
		{id: "changelog-script", run: preReleaseShell("bash bin/check-changelog-test.sh")},
		{id: "installer-report", run: preReleaseShell("bash bin/install-test.sh")},
		{id: "release-installer", run: preReleaseShell("bash bin/release-install-test.sh")},
		{id: "install-to-green", run: checkPreReleaseInstallToGreen},
		{id: "shellcheck", run: preReleaseShell("bash bin/check-shell.sh")},
		{id: "terraform", run: preReleaseShell("bash bin/check-terraform-test.sh && bash bin/check-terraform.sh")},
		{id: "markdownlint", run: runMarkdownlint},
		{id: "actionlint", run: runActionlint},
		{id: "doc-examples", run: checkPreReleaseDocExamples},
		{id: "cli-reference", run: preReleaseShell("bash bin/gen-cli-docs.sh --check")},
		{id: "config-reference", run: preReleaseShell("bash bin/gen-config-docs.sh --check")},
		{id: "sdk-reference", run: preReleaseShell("bash bin/gen-sdk-docs.sh --check")},
		{id: "api-reference", run: preReleaseShell("bash bin/gen-api-docs.sh --check")},
		{id: "api-snapshot", run: checkPreReleaseAPISnapshot},
	}
}

func checkPreReleaseModuleTidy(ctx context.Context) error {
	modules, err := committedModuleDirs(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, module := range modules {
		failures = append(failures, checkModuleTidy(ctx, module))
	}
	return errors.Join(failures...)
}

func checkModuleTidy(ctx context.Context, module string) error {
	// safety: a failed command reports its stdout only when its stderr is empty, and tidy prints download notices there.
	if _, err := sparkwing.Bash(ctx, `go -C "$MODULE" mod tidy -diff 2>&1`).Env("MODULE", module).Run(); err != nil {
		return fmt.Errorf("check that Go module %s is tidy: if the output is a diff, run `go -C %s mod tidy` and commit the result; otherwise fix the error it names: %w", module, module, err)
	}
	return nil
}

func checkPreReleaseSparkwingPin(ctx context.Context) error {
	bumpedTo, err := autoBumpSparkwingPinIfStale(ctx, sparkwing.WorkDir())
	if err != nil {
		return fmt.Errorf("auto-bump sparkwing pin: %w", err)
	}
	if bumpedTo != "" {
		sparkwing.Info(ctx, "sparkwing pin: auto-bumped to %s (commit added to push)", bumpedTo)
	}
	return nil
}

func checkPreReleaseGofmt(ctx context.Context) error {
	return runGofmt(ctx)
}

func checkPreReleaseStorePostgres(ctx context.Context) error {
	storeContext, cancelStore := context.WithTimeout(ctx, storePostgresPrePushTimeout)
	defer cancelStore()
	if err := (&StorePostgres{}).run(storeContext); err != nil {
		return fmt.Errorf("store postgres suite: %w", err)
	}
	return nil
}

func checkPreReleaseInstallToGreen(ctx context.Context) error {
	record, measured, err := measureInstallToGreen(ctx)
	if err != nil {
		return fmt.Errorf("install-to-green harness: %w", err)
	}
	if measured {
		sparkwing.Info(ctx, "install-to-green: %s", record)
	} else {
		sparkwing.Warn(ctx, "install-to-green: no measurement taken: %s", record)
	}
	return nil
}

func checkPreReleaseDocExamples(ctx context.Context) error {
	if _, err := sparkwing.Bash(ctx,
		`cd "$ROOT" && go run ./internal/doccheck "$ROOT/docs" "$ROOT"`,
	).Env("ROOT", sparkwing.WorkDir()).Env("GOWORK", "auto").Run(); err != nil {
		return fmt.Errorf("doc-examples: %w", err)
	}
	return nil
}

func checkPreReleaseAPISnapshot(ctx context.Context) error {
	return checkTrackedAPISnapshot(ctx)
}

func preReleaseShell(command string) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := sparkwing.Bash(ctx, command).Env("GOWORK", "auto").Run()
		return err
	}
}

func committedGoMods(jobContext context.Context) ([]string, error) {
	// safety: git -C anchors paths to repo root regardless of process cwd.
	output, err := sparkwing.Bash(jobContext,
		`git -C "$SPARKWING_WORKDIR" ls-files '*go.mod'`,
	).Env("SPARKWING_WORKDIR", sparkwing.WorkDir()).String()
	if err != nil {
		return nil, fmt.Errorf("list go.mod files: %w", err)
	}
	var moduleFiles []string
	for _, relativePath := range strings.Split(strings.TrimSpace(output), "\n") {
		if relativePath != "" && !isTestdataPath(relativePath) {
			moduleFiles = append(moduleFiles, relativePath)
		}
	}
	return moduleFiles, nil
}

func isTestdataPath(relativePath string) bool {
	return strings.HasPrefix(relativePath, "testdata/") || strings.Contains(relativePath, "/testdata/")
}

func committedModuleDirs(jobContext context.Context) ([]string, error) {
	moduleFiles, err := committedGoMods(jobContext)
	if err != nil {
		return nil, err
	}
	moduleDirectories := make([]string, 0, len(moduleFiles))
	for _, moduleFile := range moduleFiles {
		moduleDirectories = append(moduleDirectories, filepath.Dir(moduleFile))
	}
	return moduleDirectories, nil
}

func checkNoReplaceDirectivesInCommittedGoMods(jobContext context.Context) error {
	moduleFiles, err := committedGoMods(jobContext)
	if err != nil {
		return err
	}
	var offenders []string
	for _, relativePath := range moduleFiles {
		absolutePath := filepath.Join(sparkwing.WorkDir(), relativePath)
		contents, readError := os.ReadFile(absolutePath)
		if readError != nil {
			return fmt.Errorf("read %s: %w", relativePath, readError)
		}
		parsedModule, parseError := modfile.Parse(relativePath, contents, nil)
		if parseError != nil {
			return fmt.Errorf("parse %s: %w", relativePath, parseError)
		}
		for _, replacement := range parsedModule.Replace {
			if isSparkwingDogfoodReplace(relativePath, replacement) {
				continue
			}
			offenders = append(offenders,
				fmt.Sprintf("%s: %s => %s", relativePath, replacement.Old.Path, replacement.New.Path))
		}
	}
	if len(offenders) == 0 {
		return nil
	}
	return fmt.Errorf(
		"refusing to push: %d disallowed replace line(s) (remove and pin a released tag):\n    %s",
		len(offenders), strings.Join(offenders, "\n    "),
	)
}

func isSparkwingDogfoodReplace(path string, replacement *modfile.Replace) bool {
	if path != ".sparkwing/go.mod" || replacement.Old.Version != "" || replacement.New.Version != "" {
		return false
	}
	switch replacement.Old.Path {
	case "github.com/sparkwing-dev/sparkwing":
		return replacement.New.Path == ".."
	case "github.com/sparkwing-dev/sparkwing/sparkwing":
		return replacement.New.Path == "../sparkwing"
	default:
		return false
	}
}

func checkCommittedWorkspaceFiles(jobContext context.Context) error {
	output, err := sparkwing.Bash(jobContext,
		`git -C "$SPARKWING_WORKDIR" ls-files -- go.work go.work.sum '**/go.work' '**/go.work.sum'`,
	).Env("SPARKWING_WORKDIR", sparkwing.WorkDir()).String()
	if err != nil {
		return fmt.Errorf("scan workspace files: %w", err)
	}
	var files []string
	for _, name := range strings.Split(strings.TrimSpace(output), "\n") {
		if name != "" && name != "go.work" {
			files = append(files, name)
		}
	}
	if len(files) == 0 {
		return nil
	}
	return fmt.Errorf("refusing to push: %d disallowed workspace file(s) (only root go.work may be committed):\n    %s", len(files), strings.Join(files, "\n    "))
}

func init() {
	sparkwing.Register("PreRelease", func() sparkwing.Pipeline[PreReleaseArgs] { return &PreRelease{} })
}
