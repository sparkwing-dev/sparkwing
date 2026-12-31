package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/docs"

	"golang.org/x/mod/semver"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

type ReleaseArgs struct {
	AllowStaleDocs string `flag:"allow-stale-docs" desc:"Emergency exception as cut:documented:published versions. The cut and observed versions must match exactly and the published index signature must verify. Direct release-cut requires --version."`
	Commit         string `flag:"commit" desc:"Source commit, default HEAD (origin/main for weekly-release). Must be on origin/main. Successful exact-SHA push CI reuses verification; otherwise manual releases run local checks."`
	Version        string `flag:"version" desc:"Explicit release version (e.g. v0.24.0); sparkwing is locked to v0.x, so v1.0.0+ is refused. When empty, derived from latest origin tag + --bump."`
	Bump           string `flag:"bump" desc:"Auto-bump kind when --version is empty: patch|minor|major. Default: minor"`
}

type Release struct {
	sparkwing.Base
	args      ReleaseArgs
	homeError error
}

func (Release) ShortHelp() string {
	return "Tag and push a public sparkwing version (kicks GH-Actions release)"
}

func (Release) Help() string {
	return "For an isolated preview, run HOME=\"$(mktemp -d)\" SPARKWING_HOME=\"$(mktemp -d)\" sparkwing run release --dry-run. Select --commit SHA (default HEAD), require it on origin/main, and create a detached worktree. The selected source compiles and runs release-cut with a private SPARKWING_HOME. Successful exact-source CI replaces the broad build/lint/short suite under the pre-launch desktop-load waiver. Without that receipt, the manual cut runs those checks locally before publication. Published-version freshness, the verified TypeScript SDK publication decision, Go directives, coherent SDK pins, changelog links, docs sidebar, published docs, changelog/migration fragment collection and schema/wire checks still run. The published-docs check refuses the cut while https://sparkwing.dev/llms.txt documents a release older than the latest stable release in the signed https://sparkwing.dev/versions.json index; an emergency --allow-stale-docs cut:documented:published permits that exact version mismatch; the check fails closed, so a site outage, an unreadable docs title or an unverifiable index blocks the cut until the site answers. The SDK has independent sparkwing/v0.x.y tags selected by source digest. Changed SDK source runs module and Go/TS conformance tests, publishes first, and must resolve through the Go proxy before engine metadata preparation. Prepared notes consume their source and mirror fragments. After those gates pass, commit only the prepared release notes and pins, and tag that release commit. Merge the metadata into fresh main in a separate detached worktree, preserving newer unreleased notes, then atomically push the merge and immutable tag. Retry only publication when main advances. Neither the caller checkout nor the tag incorporates newer main code. A failed cut retains its worktree for inspection. The tag workflow builds, signs and publishes artifacts. Once a tag is published, fixes require a later patch tag. This pipeline requires an isolated SPARKWING_HOME rather than ~/.sparkwing."
}

func (Release) Examples() []sparkwing.Example {
	return []sparkwing.Example{
		{Comment: "Auto-pick version by bumping latest origin tag", Command: "SPARKWING_HOME=\"$(mktemp -d)\" sparkwing run release --allow-risk destructive,prod"},
		{Comment: "Release an exact green commit", Command: "SPARKWING_HOME=\"$(mktemp -d)\" sparkwing run release --allow-risk destructive,prod -- --version v0.24.0 --commit SHA"},
		{Comment: "Preview without pushing", Command: "SPARKWING_HOME=\"$(mktemp -d)\" sparkwing run release --dry-run"},
	}
}

func (r *Release) Plan(_ context.Context, plan *sparkwing.Plan, in ReleaseArgs, _ sparkwing.RunContext) error {
	if r.homeError != nil {
		return fmt.Errorf("release: %w", r.homeError)
	}
	plan.Concurrency(weeklyReleaseRuns)
	sparkwing.Job(plan, "release-commit", &weeklyReleaseJob{RepoDir: sparkwing.WorkDir(), Args: in}).
		Inline().Cores(lightJobCores).Timeout(90 * time.Minute)
	return nil
}

type ReleaseCut struct{ Release }

func (r *ReleaseCut) Plan(_ context.Context, plan *sparkwing.Plan, in ReleaseArgs, _ sparkwing.RunContext) error {
	if r.homeError != nil {
		return fmt.Errorf("release: %w", r.homeError)
	}
	if in.AllowStaleDocs != "" && strings.TrimSpace(in.Version) == "" {
		return errors.New("release-cut: --allow-stale-docs requires an explicit --version")
	}
	r.args = in

	// safety: Plan is pure-declarative, so it reads WorkDir rather than calling
	// repoRoot, whose .git stat is I/O the plan-io linter refuses here. The jobs
	// below run git in this directory and fail there when it is not a checkout.
	repoDir := sparkwing.WorkDir()
	if repoDir == "" {
		return errors.New("release: no working directory; run this pipeline from a tree with a .sparkwing directory above it")
	}

	discover := sparkwing.Job(plan, "discover-version", &resolveVersionJob{
		Explicit: r.args.Version,
		Bump:     r.args.Bump,
		RepoDir:  repoDir,
	}).Inline()
	versionRef := sparkwing.RefTo[string](discover)

	validate := sparkwing.Job(plan, "validate-version", &validateVersionJob{
		Version: versionRef,
		RepoDir: repoDir,
	})
	validate.Needs(discover)

	clean := sparkwing.Job(plan, "check-clean-tree", &checkCleanTreeJob{
		RepoDir: repoDir,
		Source:  in.Commit,
	})

	// safety: the class judges the tree the tag will carry, and it judges it
	// before prepare-changelog writes, so no lint or suite reads a checkout
	// that changes under it.
	cutChecks := sparkwing.Job(plan, "release-cut-checks", &releaseCutChecksJob{Version: strings.TrimSpace(in.Version), AllowStaleDocs: in.AllowStaleDocs}).
		Timeout(time.Hour)

	sdk := sparkwing.Job(plan, "release-sdk", &releaseSDKJob{RepoDir: repoDir, Source: in.Commit}).Inline().Timeout(30 * time.Minute)
	sdk.Needs(clean, validate, cutChecks)

	changelog := sparkwing.Job(plan, "prepare-changelog", &prepareChangelogJob{
		RepoDir: repoDir,
		Version: versionRef,
	})
	changelog.Needs(discover, validate, clean, cutChecks, sdk)

	schemaGate := sparkwing.Job(plan, "gate-schema-changelog", &checkSchemaBreakJob{
		RepoDir: repoDir,
		Version: versionRef,
	})
	schemaGate.Needs(discover, changelog)

	wireGate := sparkwing.Job(plan, "gate-wire-changelog", &checkWireBreakJob{
		RepoDir: repoDir,
		Version: versionRef,
	})
	wireGate.Needs(discover, changelog)

	scrubGate := sparkwing.Job(plan, "gate-docs-scrub", &checkReleaseDocsScrubJob{RepoDir: repoDir})
	scrubGate.Needs(changelog)

	commit := sparkwing.Job(plan, "commit-changelog", &commitChangelogJob{
		SDKVersion: sparkwing.RefTo[string](sdk),
		Version:    versionRef,
		RepoDir:    repoDir,
	})
	commit.Needs(changelog, schemaGate, wireGate, scrubGate)

	pushTag := sparkwing.Job(plan, "push-tag", &pushTagJob{
		Version:       versionRef,
		Commit:        sparkwing.RefTo[string](commit),
		DocsException: sparkwing.RefTo[string](cutChecks),
		Source:        in.Commit,
		RepoDir:       repoDir,
	}).Inline()
	pushTag.Needs(commit, cutChecks)
	return nil
}

type releaseCutChecksJob struct {
	sparkwing.Base
	sparkwing.Produces[string]
	Version        string
	AllowStaleDocs string
}

const releaseLintLockAllowance = 30 * time.Minute

// perf: exact-source CI can replace these broad checks while release policy checks still run.
func (j *releaseCutChecksJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	w.FailurePolicy(sparkwing.FailFast)
	budget := newTierBudget("release cut", releaseCutBudget+releaseLintLockAllowance)
	build := budget.step(w, "build", runBuild)
	lint := budget.step(w, "lint", func(ctx context.Context) error {
		return runGolangciLintWithin(ctx, releaseCutBudget+releaseLintLockAllowance)
	}).Needs(build)
	frontend := budget.step(w, "frontend-deps", runFrontendDeps).Needs(lint)
	sdk := budget.step(w, "sdk-typescript", runTypeScriptSDK).Needs(frontend)
	tests := budget.step(w, "test", runShortTest).Needs(sdk)
	// safety: these checks only read, so a dry run reports what the cut would refuse.
	// perf: a shared policy root keeps every release guard selected when desktop cuts reuse CI evidence.
	freshness := budget.step(w, "version-freshness", func(ctx context.Context) error {
		return checkPublishedVersionsFreshness(ctx, sparkwing.WorkDir())
	}).Needs(tests).SafeWithoutDryRun()
	budget.step(w, "typescript-release", func(ctx context.Context) error {
		return checkTypeScriptRelease(ctx, sparkwing.WorkDir())
	}).Needs(freshness).SafeWithoutDryRun()
	budget.step(w, "go-directives", checkGoDirectives).Needs(freshness).SafeWithoutDryRun()
	budget.step(w, "sdk-pins", func(context.Context) error {
		return checkReleasePins(sparkwing.WorkDir())
	}).Needs(freshness).SafeWithoutDryRun()
	budget.step(w, "changelog-links", checkTrackedChangelogLinks).Needs(freshness).SafeWithoutDryRun()
	budget.step(w, "docs-sidebar", checkDocsSidebar).Needs(freshness).SafeWithoutDryRun()
	publishedDocs := budgetValueStep(budget, w, "published-docs", func(ctx context.Context) (string, error) {
		return checkPublishedDocs(ctx, sparkwing.WorkDir(), j.Version, j.AllowStaleDocs)
	}).Needs(freshness).SafeWithoutDryRun()
	budget.verdict(w)
	return publishedDocs, nil
}

func checkReleasePins(repoDir string) error {
	_, aligned, err := coherentReleaseVersionArtifacts(repoDir)
	if err != nil {
		return fmt.Errorf("release sdk-pins: %w", err)
	}
	if !aligned {
		return fmt.Errorf("release sdk-pins: align %s, %s, .sparkwing/go.mod and %s/go.mod before cutting a release",
			scaffoldFallbackRel, scaffoldAPISnapshotRel, kubernetesE2EPipelineModuleRel)
	}
	return nil
}

func repoRoot() (string, error) {
	d := sparkwing.WorkDir()
	if d == "" {
		return "", errors.New("sparkwing.WorkDir() returned empty")
	}
	// safety: go test runs a package from its own directory, so the checkout
	// root is the nearest ancestor that holds .git, not the working directory.
	for dir := d; ; {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("not a git repo at %s or above it", d)
		}
		dir = parent
	}
}

type resolveVersionJob struct {
	sparkwing.Base
	sparkwing.Produces[string]

	Explicit string
	Bump     string
	RepoDir  string
}

func (j *resolveVersionJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	return sparkwing.Step(w, "run", j.run).SafeWithoutDryRun(), nil
}

func (j *resolveVersionJob) run(ctx context.Context) (string, error) {
	if s := strings.TrimSpace(j.Explicit); s != "" {
		if err := validateReleaseVersion(s); err != nil {
			return "", err
		}
		sparkwing.Info(ctx, "using explicit version: %s", s)
		return s, nil
	}
	bump := strings.TrimSpace(j.Bump)
	if bump == "" {
		bump = "minor"
	}
	switch bump {
	case "patch", "minor", "major":
	default:
		return "", fmt.Errorf("release: --bump must be patch|minor|major (got %q)", bump)
	}
	latest, err := latestSemverTagIn(ctx, j.RepoDir)
	if err != nil {
		return "", fmt.Errorf("release: resolve latest tag: %w", err)
	}
	if latest == "" {
		sparkwing.Info(ctx, "no existing tag; defaulting to v0.1.0")
		return "v0.1.0", nil
	}
	next, err := bumpVersion(latest, bump)
	if err != nil {
		return "", fmt.Errorf("release: bump %s: %w", latest, err)
	}
	if err := validateReleaseVersion(next); err != nil {
		return "", err
	}
	sparkwing.Info(ctx, "bumped %s -> %s (%s)", latest, next, bump)
	return next, nil
}

type validateVersionJob struct {
	sparkwing.Base
	Version sparkwing.Ref[string]
	RepoDir string
}

func (j *validateVersionJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	sparkwing.Step(w, "run", j.run).SafeWithoutDryRun()
	return nil, nil
}

func (j *validateVersionJob) run(ctx context.Context) error {
	version := j.Version.Get(ctx)
	if err := validateReleaseVersion(version); err != nil {
		return err
	}
	newest, err := latestSemverTagIn(ctx, j.RepoDir)
	if err != nil {
		return fmt.Errorf("release: resolve the newest tag on origin: %w", err)
	}
	if err := requireAheadOfNewestTag(version, newest); err != nil {
		return err
	}
	if newest == "" {
		sparkwing.Info(ctx, "origin carries no release tag; %s is the first", version)
		return nil
	}
	sparkwing.Info(ctx, "version %s is ahead of the newest tag on origin (%s)", version, newest)
	return nil
}

// safety: published module tags are immutable, so every release must outrank the newest origin tag.
func requireAheadOfNewestTag(version, newest string) error {
	if newest == "" {
		return nil
	}
	if semver.Compare(version, newest) > 0 {
		return nil
	}
	return fmt.Errorf("release: version %s is not ahead of %s, the newest tag on origin; "+
		"a release tag must outrank every published version (never force-push a module tag), so pick a higher one", version, newest)
}

type checkCleanTreeJob struct {
	Source string
	sparkwing.Base
	RepoDir string
}

func (j *checkCleanTreeJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	sparkwing.Step(w, "run", j.run).SafeWithoutDryRun()
	return nil, nil
}

func (j *checkCleanTreeJob) run(ctx context.Context) error {
	if j.Source == "" {
		return errors.New("release-cut: use sparkwing run release -- --commit SHA to select an isolated source")
	}
	head, err := runGitIn(ctx, j.RepoDir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(head) != j.Source {
		return fmt.Errorf("release-cut: HEAD must be selected source %s (got %s)", j.Source, strings.TrimSpace(head))
	}
	if _, err := runGitIn(ctx, j.RepoDir, "symbolic-ref", "-q", "HEAD"); err == nil {
		return errors.New("release-cut: source must be a detached worktree; use sparkwing run release")
	}
	out, err := runGitIn(ctx, j.RepoDir, "status", "--porcelain")
	if err != nil {
		return fmt.Errorf("release: git status: %w", err)
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("release: working tree is dirty:\n%s\ncommit or stash before releasing", strings.TrimSpace(out))
	}
	sparkwing.Info(ctx, "working tree is clean")
	return nil
}

type prepareChangelogJob struct {
	sparkwing.Base
	RepoDir string
	Version sparkwing.Ref[string]
}

const embeddedChangelogRel = "pkg/docs/changelog.md"

func embeddedChangelogPath(repoDir string) string {
	return filepath.Join(repoDir, filepath.FromSlash(embeddedChangelogRel))
}

func writeChangelogPair(repoDir, body string) error {
	if err := os.WriteFile(filepath.Join(repoDir, "CHANGELOG.md"), []byte(body), 0o644); err != nil {
		return fmt.Errorf("write CHANGELOG.md: %w", err)
	}
	if err := os.WriteFile(embeddedChangelogPath(repoDir), []byte(body), 0o644); err != nil {
		return fmt.Errorf("sync %s: %w", embeddedChangelogRel, err)
	}
	return nil
}

func (j *prepareChangelogJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	sparkwing.Step(w, "run", j.run).DryRun(j.dryRun)
	return nil, nil
}

func (j *prepareChangelogJob) run(ctx context.Context) error {
	version := j.Version.Get(ctx)
	body, action, err := j.planned(version)
	if err != nil {
		return err
	}
	switch action.kind {
	case rewriteNoop:
		sparkwing.Info(ctx, "CHANGELOG.md already has [%s] section (%d entries); skipping rewrite", version, action.versionEntries)
	case rewriteApply:
		sparkwing.Info(ctx, "renaming CHANGELOG.md [Unreleased] -> [%s] (%d entries)", version, action.unreleasedEntries)
	}
	roll, err := planMigrationRollIn(j.RepoDir, body, version, releaseDateFor(body, version))
	if err != nil {
		return fmt.Errorf("release: %w", err)
	}
	if !roll.needed {
		pending, err := filepath.Glob(filepath.Join(j.RepoDir, migrationsDirRel, "unreleased", "*.md"))
		if err != nil {
			return err
		}
		if len(pending) > 0 {
			return errors.New("release: migration fragments need a (Breaking) changelog entry before they can be collected")
		}
	}
	staged := []string{"CHANGELOG.md", embeddedChangelogRel}
	switch {
	case roll.needed && roll.guideOnDisk:
		body = roll.changelogBody
		written, err := writeMigrationRoll(j.RepoDir, roll)
		if err != nil {
			return fmt.Errorf("release: %w", err)
		}
		staged = append(staged, written...)
		sparkwing.Info(ctx, "docs/migrations/%s was already written; repointed %d link(s), indexed it and reset _unreleased.md",
			roll.guideName, roll.repointed)
	case roll.needed:
		body = roll.changelogBody
		written, err := writeMigrationRoll(j.RepoDir, roll)
		if err != nil {
			return fmt.Errorf("release: %w", err)
		}
		staged = append(staged, written...)
		sparkwing.Info(ctx, "rolled docs/migrations/_unreleased.md -> %s (%d breaking entries, %d links repointed) and indexed it",
			roll.guideName, roll.breaking, roll.repointed)
	default:
		sparkwing.Info(ctx, "[%s] carries no (Breaking) entry, so %s ships without a migration guide", version, version)
	}
	if err := writeChangelogPair(j.RepoDir, body); err != nil {
		return fmt.Errorf("release: %w", err)
	}
	if err := checkChangelogSection(ctx, j.RepoDir, version); err != nil {
		return fmt.Errorf("release changelog-section: %w", err)
	}
	if err := checkMigrationGuide(ctx, j.RepoDir, version); err != nil {
		return fmt.Errorf("release migration-guide: %w", err)
	}
	if roll.needed {
		if err := checkReleaseDocsGrammar(ctx, j.RepoDir); err != nil {
			return fmt.Errorf("release docs-grammar: %w", err)
		}
	}
	consumed, err := consumeReleaseFragments(j.RepoDir)
	if err != nil {
		return err
	}
	staged = append(staged, consumed...)
	if _, err := runGitIn(ctx, j.RepoDir, append([]string{"add", "--"}, staged...)...); err != nil {
		return fmt.Errorf("release: git add changelog: %w", err)
	}
	sparkwing.Info(ctx, "staged release notes for %s; commit waits for the schema and wire gates", version)
	return nil
}

type commitChangelogJob struct {
	SDKVersion sparkwing.Ref[string]
	sparkwing.Base
	sparkwing.Produces[string]
	RepoDir string
	Version sparkwing.Ref[string]
}

func (j *commitChangelogJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	return sparkwing.Step(w, "run", func(ctx context.Context) (string, error) {
		if err := j.run(ctx); err != nil {
			return "", err
		}
		commit, err := runGitIn(ctx, j.RepoDir, "rev-parse", "--verify", "HEAD^{commit}")
		return strings.TrimSpace(commit), err
	}).DryRun(func(ctx context.Context) error {
		sparkwing.Info(ctx, "dry-run: would commit prepared release notes and SDK pins for %s after all gates pass", j.Version.Get(ctx))
		return nil
	}), nil
}

func (j *commitChangelogJob) run(ctx context.Context) error {
	version := j.Version.Get(ctx)
	// safety: changing the sealed SDK pin before this job starts prevents source acquisition.
	if err := prepareReleasePins(ctx, j.RepoDir, j.SDKVersion.Get(ctx)); err != nil {
		return err
	}
	if _, err := runGitIn(ctx, j.RepoDir, append([]string{"add", "--", "go.mod", "go.sum"}, sparkwingPinArtifacts...)...); err != nil {
		return err
	}
	pending, err := runGitIn(ctx, j.RepoDir, append([]string{"diff", "--cached", "--no-renames", "--name-only", "--"}, releasePreparedPaths(version)...)...)
	if err != nil {
		return fmt.Errorf("release: read the staged set: %w", err)
	}
	if strings.TrimSpace(pending) == "" {
		sparkwing.Info(ctx, "the rename and the guide are already committed for %s; nothing to commit", version)
		return nil
	}
	rolled := slices.Contains(strings.Fields(pending), migrationsDirRel+"/"+version+".md")
	if _, err := runGitIn(ctx, j.RepoDir, append([]string{"commit", "--no-verify", "-m", releaseCommitSubject(version, rolled), "--"}, strings.Fields(pending)...)...); err != nil {
		return fmt.Errorf("release: git commit CHANGELOG.md: %w", err)
	}
	sparkwing.Info(ctx, "committed CHANGELOG.md rewrite for %s", version)
	return nil
}

func releasePreparedPaths(version string) []string {
	paths := append([]string{"CHANGELOG.md", embeddedChangelogRel, "go.mod", "go.sum"}, sparkwingPinArtifacts...)
	paths = append(paths, releaseFragmentDirs...)
	for _, name := range []string{version + ".md", unreleasedGuideName, migrationIndexName} {
		paths = append(paths, migrationFileRels(name)...)
	}
	return paths
}

func prepareReleasePins(ctx context.Context, repoDir, version string) error {
	if err := validateReleaseVersion(version); err != nil {
		return err
	}
	if _, err := sparkwing.Exec(ctx, "go", "mod", "edit", "-require", sdkModulePath+"@"+version).Dir(repoDir).Env("GOWORK", "off").Run(); err != nil {
		return err
	}
	if _, err := sparkwing.Exec(ctx, "go", "mod", "tidy").Dir(repoDir).Env("GOWORK", "off").Run(); err != nil {
		return err
	}

	if err := bumpFallbackSDKVersionFile(repoDir, version); err != nil {
		return err
	}
	for _, module := range []string{".sparkwing", kubernetesE2EPipelineModuleRel} {
		if err := bumpPipelineModulePin(ctx, repoDir, module, version); err != nil {
			return err
		}
	}
	return regenerateScaffoldAPISnapshot(ctx, repoDir)
}

func releaseCommitSubject(version string, rolled bool) string {
	if rolled {
		return "release: " + version + " changelog and migration guide"
	}
	return "release: " + version + " changelog"
}

// safety: the index row dates the release the changelog heading dates it, so a
// rerun over an already-renamed section does not claim a second date.
func releaseDateFor(body, version string) string {
	if d := releaseSectionDate(body, version); d != "" {
		return d
	}
	return time.Now().UTC().Format("2006-01-02")
}

func (j *prepareChangelogJob) planned(version string) (string, changelogRewrite, error) {
	body, err := readChangelog(j.RepoDir)
	if err != nil {
		return "", changelogRewrite{}, fmt.Errorf("release: read CHANGELOG.md: %w", err)
	}
	action, err := planChangelogRewrite(string(body), version)
	if err != nil {
		return "", changelogRewrite{}, fmt.Errorf("release: %w", err)
	}
	if action.kind == rewriteApply {
		return action.newBody, action, nil
	}
	return string(body), action, nil
}

func (j *prepareChangelogJob) dryRun(ctx context.Context) error {
	version := j.Version.Get(ctx)
	body, action, err := j.planned(version)
	if err != nil {
		return err
	}
	switch action.kind {
	case rewriteNoop:
		sparkwing.Info(ctx, "dry-run: CHANGELOG.md already has [%s] (%d entries); rewrite would be a no-op", version, action.versionEntries)
	case rewriteApply:
		sparkwing.Info(ctx, "dry-run: would rename [Unreleased] -> [%s] (%d entries) and stage", version, action.unreleasedEntries)
	}
	sparkwing.Info(ctx, "dry-run: would align scaffold, API snapshot and pipeline module pins to the selected independent SDK version for engine %s", version)
	roll, err := planMigrationRollIn(j.RepoDir, body, version, releaseDateFor(body, version))
	if err != nil {
		return fmt.Errorf("release: %w", err)
	}
	switch {
	case roll.needed && roll.guideOnDisk:
		sparkwing.Info(ctx, "dry-run: docs/migrations/%s is already written; would repoint %d link(s), reset _unreleased.md, and index it as %q",
			roll.guideName, roll.repointed, roll.summary)
	case roll.needed:
		sparkwing.Info(ctx, "dry-run: would rename docs/migrations/_unreleased.md -> %s for %d breaking entries, repoint %d link(s), write a fresh _unreleased.md, and index it as %q",
			roll.guideName, roll.breaking, roll.repointed, roll.summary)
	default:
		sparkwing.Info(ctx, "dry-run: [%s] carries no (Breaking) entry, so no migration guide would be rolled", version)
	}
	return nil
}

type changelogRewriteKind int

const (
	rewriteApply changelogRewriteKind = iota
	rewriteNoop
)

type changelogRewrite struct {
	kind              changelogRewriteKind
	newBody           string
	unreleasedEntries int
	versionEntries    int
}

func planChangelogRewrite(body, version string) (changelogRewrite, error) {
	unreleased, err := unreleasedEntries(body)
	if err != nil {
		return changelogRewrite{}, fmt.Errorf("parse CHANGELOG.md: %w", err)
	}
	versionCount, err := versionEntries(body, version)
	if err != nil {
		return changelogRewrite{}, fmt.Errorf("parse CHANGELOG.md: %w", err)
	}
	switch {
	case versionCount > 0 && unreleased == 0:
		return changelogRewrite{kind: rewriteNoop, versionEntries: versionCount}, nil
	case versionCount > 0 && unreleased > 0:
		return changelogRewrite{}, fmt.Errorf(
			"CHANGELOG.md has BOTH [Unreleased] (%d entries) and [%s] (%d entries) populated -- "+
				"consolidate the entries under one section before re-running",
			unreleased, version, versionCount,
		)
	case unreleased == 0:
		return changelogRewrite{}, fmt.Errorf(
			"CHANGELOG.md [Unreleased] is empty -- no entries to ship as %s. "+
				"Add at least one entry under Added/Changed/Fixed/Removed/Security before re-running release",
			version,
		)
	}
	newBody, err := rewriteUnreleasedToVersion(body, version, time.Now().UTC().Format("2006-01-02"))
	if err != nil {
		return changelogRewrite{}, err
	}
	return changelogRewrite{
		kind:              rewriteApply,
		newBody:           newBody,
		unreleasedEntries: unreleased,
	}, nil
}

func rewriteUnreleasedToVersion(body, version, date string) (string, error) {
	for _, section := range docs.ParseChangelog(body) {
		if !strings.EqualFold(section.Version, "Unreleased") {
			continue
		}
		newHeader := "## [Unreleased]\n\n## [" + version + "] - " + date
		return body[:section.Start] + newHeader + body[section.HeaderEnd:], nil
	}
	return "", fmt.Errorf("CHANGELOG.md has no [Unreleased] heading to rewrite")
}

func versionEntries(body, version string) (int, error) {
	target := strings.TrimSpace(version)
	if target == "" {
		return 0, fmt.Errorf("empty version")
	}
	for _, section := range docs.ParseChangelog(body) {
		if strings.EqualFold(section.Version, target) {
			return len(section.Entries), nil
		}
	}
	return 0, nil
}

func unreleasedEntries(body string) (int, error) { return versionEntries(body, "Unreleased") }

type pushTagJob struct {
	Source string
	sparkwing.Base
	Version       sparkwing.Ref[string]
	Commit        sparkwing.Ref[string]
	DocsException sparkwing.Ref[string]
	RepoDir       string
	git           releaseGitRunner
}

func (j *pushTagJob) gitRunner() releaseGitRunner {
	if j.git.deadline == nil {
		return newReleaseGitRunner()
	}
	return j.git
}

func (j *pushTagJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	sparkwing.Step(w, "run", j.run).
		DryRun(j.dryRun).
		Risk("destructive", "prod")
	return nil, nil
}

func (j *pushTagJob) run(ctx context.Context) error {
	version := j.Version.Get(ctx)
	g := j.gitRunner()
	remote, err := g.git(ctx, j.RepoDir, "ls-remote", "--tags", "origin", "refs/tags/"+version)
	if err != nil {
		return fmt.Errorf("release: re-check remote tags: %w", err)
	}
	if strings.TrimSpace(remote) != "" {
		return fmt.Errorf("release: tag %s appeared on origin between validate and push (race); abort", version)
	}
	if j.Source == "" {
		return errors.New("release: missing selected source commit; use sparkwing run release -- --commit SHA")
	}
	commit := strings.TrimSpace(j.Commit.Get(ctx))
	if commit == "" {
		return errors.New("release: missing changelog commit; run commit-changelog before push-tag")
	}
	stale, err := g.staleReleaseTag(ctx, j.RepoDir, version)
	if err != nil {
		return err
	}
	annotation := "Release " + version
	if j.DocsException.JobID != "" {
		if exception := j.DocsException.Get(ctx); exception != "" {
			annotation += "\n\nstale docs exception: " + exception
		}
	}
	tag := []string{"tag", "-a", version, commit, "-m", annotation}
	if stale {
		tag = append([]string{"tag", "-f"}, tag[1:]...)
	}
	if _, err := g.git(ctx, j.RepoDir, tag...); err != nil {
		return fmt.Errorf("release: create tag: %w", err)
	}
	return publishRelease(ctx, g, j.RepoDir, j.Source, commit, version)
}

func (j *pushTagJob) dryRun(ctx context.Context) error {
	version := j.Version.Get(ctx)
	sparkwing.Info(ctx, "dry-run: would tag the detached changelog commit as %s (replacing an unpushed local tag left by an interrupted cut), merge its metadata into fresh main, and atomically push main + tag with --no-verify, each git command bounded by a timeout", version)
	return nil
}

// safety: tag discovery and publication must accept the same version grammar.
var releaseTagGrammar = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

func isReleaseTagShape(v string) bool {
	return releaseTagGrammar.MatchString(v)
}

func validateReleaseVersion(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return errors.New("release: --version is required (e.g. --version v0.6.1)")
	}
	if !isReleaseTagShape(v) {
		return fmt.Errorf("release: version %q is not a vMAJOR.MINOR.PATCH release tag "+
			"(leading zeros and +build metadata are not allowed)", v)
	}
	if semver.Prerelease(v) != "" {
		return fmt.Errorf("release: version %q is a pre-release; the pipeline only cuts stable tags", v)
	}
	if !onReleaseLine(v) {
		return fmt.Errorf("release: version %q is v1.0.0+ but sparkwing is locked to v0.x. "+
			"Bumping to v1+ commits the public API surface (see VERSIONING.md); "+
			"if that's intentional, remove the pre-1.0 lock in .sparkwing/jobs/release.go and resubmit", v)
	}
	return nil
}

func tagExistsOnRemote(ctx context.Context, repoDir, tag string) (bool, error) {
	out, err := runGitIn(ctx, repoDir, "ls-remote", "--tags", "origin", "refs/tags/"+tag)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

func runGitIn(ctx context.Context, dir string, args ...string) (string, error) {
	res, err := sparkwing.Exec(ctx, "git", args...).Dir(dir).Capture()
	if err != nil {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return res.Stdout, nil
}

// safety: v1.0.0 through v1.6.1 are retracted tombstone tags the module proxy
// safety: keeps forever (see the retract block in go.mod), so the release line
// safety: stops below them. Pre-releases do count: dropping one here would let
// safety: this pipeline cut a version behind one already published.
const releaseLineCeiling = "v1.0.0"

func onReleaseLine(tag string) bool {
	return isReleaseTagShape(tag) && semver.Compare(tag, releaseLineCeiling) < 0
}

func highestReleaseTag(tags []string) string {
	var best string
	for _, t := range tags {
		if !onReleaseLine(t) {
			continue
		}
		if best == "" || semver.Compare(t, best) > 0 {
			best = t
		}
	}
	return best
}

// safety: release-verify judges a tag that already exists, so the release
// safety: being judged is in its own tag list and must not be its own predecessor.
func previousReleaseTag(ctx context.Context, repoDir, version string) (string, error) {
	tags, err := remoteReleaseTags(ctx, repoDir)
	if err != nil {
		return "", err
	}
	tags = slices.DeleteFunc(tags, func(t string) bool { return t == version })
	return highestReleaseTag(tags), nil
}

func latestSemverTagIn(ctx context.Context, repoDir string) (string, error) {
	tags, err := remoteReleaseTags(ctx, repoDir)
	if err != nil {
		return "", err
	}
	return highestReleaseTag(tags), nil
}

func remoteReleaseTags(ctx context.Context, repoDir string) ([]string, error) {
	out, err := runGitIn(ctx, repoDir, "ls-remote", "--tags", "origin")
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		ref := fields[1]
		const prefix = "refs/tags/"
		if !strings.HasPrefix(ref, prefix) {
			continue
		}
		tags = append(tags, strings.TrimSuffix(strings.TrimPrefix(ref, prefix), "^{}"))
	}
	return tags, nil
}

func bumpVersion(v, kind string) (string, error) {
	if !semver.IsValid(v) {
		return "", fmt.Errorf("not semver: %s", v)
	}
	parts := strings.Split(strings.TrimPrefix(v, "v"), ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("not vX.Y.Z: %s", v)
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(parts[0], "%d", &major); err != nil {
		return "", err
	}
	if _, err := fmt.Sscanf(parts[1], "%d", &minor); err != nil {
		return "", err
	}
	if _, err := fmt.Sscanf(parts[2], "%d", &patch); err != nil {
		return "", err
	}
	switch kind {
	case "major":
		major++
		minor = 0
		patch = 0
	case "minor":
		minor++
		patch = 0
	case "patch":
		patch++
	default:
		return "", fmt.Errorf("bump kind %q not in patch|minor|major", kind)
	}
	return fmt.Sprintf("v%d.%d.%d", major, minor, patch), nil
}

const storeSchemaSourcePath = "internal/store/store.go"

var storeSchemaConstRe = regexp.MustCompile(`(?m)^const\s+expectedSchemaVersion\s*=\s*(\d+)\b`)

var storeSchemaSQLPaths = []string{"internal/store/schema.sql"}

// safety: a store refuses to open when its recorded baseline differs from the embedded one, so a
// released baseline edit without a versioned upgrade leaves every existing store unopenable.
func schemaSQLDrift(prevTag string, schema int, prev, cur map[string]string) error {
	var changed []string
	for _, path := range storeSchemaSQLPaths {
		if before, ok := prev[path]; !ok || before != cur[path] {
			changed = append(changed, path)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	return fmt.Errorf("release: schema SQL changed without bumping the schema version: %s differ from %s at schema %d; "+
		"bump expectedSchemaVersion in %s and mark the change (Breaking)",
		strings.Join(changed, " and "), prevTag, schema, storeSchemaSourcePath)
}

func parseStoreSchemaVersion(goSource string) (int, error) {
	m := storeSchemaConstRe.FindStringSubmatch(goSource)
	if m == nil {
		return 0, fmt.Errorf("no `const expectedSchemaVersion = N` in %s", storeSchemaSourcePath)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, fmt.Errorf("parse %s schema version %q: %w", storeSchemaSourcePath, m[1], err)
	}
	return n, nil
}

// safety: prepare-changelog writes the versioned migration page after the broad checks, and the short suite skips
// the scrub, so the cut scrubs the prepared pages itself, even when exact-source CI replaced those checks.
type checkReleaseDocsScrubJob struct {
	sparkwing.Base
	RepoDir string
}

const releaseDocsScrubCommand = "go test -count=1 -run '^TestEmbeddedDocsCarryNothingPrivate$' ./pkg/docs"

func (j *checkReleaseDocsScrubJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	sparkwing.Step(w, "run", j.run).SafeWithoutDryRun()
	return nil, nil
}

func (j *checkReleaseDocsScrubJob) run(ctx context.Context) error {
	if _, err := sparkwing.Bash(ctx, releaseDocsScrubCommand).Dir(j.RepoDir).Env("GOWORK", "auto").Run(); err != nil {
		return fmt.Errorf("release docs-scrub: the prepared release pages carry private text: %w", err)
	}
	return nil
}

type checkSchemaBreakJob struct {
	sparkwing.Base
	RepoDir string
	Version sparkwing.Ref[string]
}

func (j *checkSchemaBreakJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	sparkwing.Step(w, "run", j.run).SafeWithoutDryRun()
	return nil, nil
}

func (j *checkSchemaBreakJob) run(ctx context.Context) error {
	return checkSchemaBreak(ctx, j.RepoDir, j.Version.Get(ctx))
}

func checkSchemaBreak(ctx context.Context, repoDir, version string) error {
	prevTag, err := previousReleaseTag(ctx, repoDir, version)
	if err != nil {
		return fmt.Errorf("release: resolve previous tag for schema gate: %w", err)
	}
	if prevTag == "" {
		sparkwing.Info(ctx, "no previous release tag; skipping schema-break changelog gate")
		return nil
	}
	curSrc, err := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(storeSchemaSourcePath)))
	if err != nil {
		return fmt.Errorf("release: read %s: %w", storeSchemaSourcePath, err)
	}
	curSchema, err := parseStoreSchemaVersion(string(curSrc))
	if err != nil {
		return fmt.Errorf("release: current schema: %w", err)
	}
	prevSrc, present, err := fileAtTag(ctx, repoDir, prevTag, storeSchemaSourcePath)
	if err != nil {
		return fmt.Errorf("release: read %s at %s: %w", storeSchemaSourcePath, prevTag, err)
	}
	// safety: a tag that kept its store elsewhere has no schema this one can
	// open, so it counts as a change the changelog must mark.
	prevSchema := 0
	if present {
		if prevSchema, err = parseStoreSchemaVersion(prevSrc); err != nil {
			return fmt.Errorf("release: schema at %s: %w", prevTag, err)
		}
	} else {
		sparkwing.Info(ctx, "%s does not exist at %s, so the store at schema %d is new", storeSchemaSourcePath, prevTag, curSchema)
	}
	if present && prevSchema == curSchema {
		prevSQL, curSQL := map[string]string{}, map[string]string{}
		for _, path := range storeSchemaSQLPaths {
			cur, err := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(path)))
			if err != nil {
				return fmt.Errorf("release: read %s: %w", path, err)
			}
			curSQL[path] = string(cur)
			// safety: a file the tag lacks reads as changed, which fails loudly rather than passing a schema nobody compared.
			prev, present, err := fileAtTag(ctx, repoDir, prevTag, path)
			if err != nil {
				return fmt.Errorf("release: read %s at %s: %w", path, prevTag, err)
			}
			if present {
				prevSQL[path] = prev
			}
		}
		if err := schemaSQLDrift(prevTag, curSchema, prevSQL, curSQL); err != nil {
			return err
		}
		sparkwing.Info(ctx, "runs-store schema unchanged since %s (schema %d); gate passes", prevTag, curSchema)
		return nil
	}
	body, err := readChangelog(repoDir)
	if err != nil {
		return fmt.Errorf("release: read CHANGELOG.md: %w", err)
	}
	issues := LintSchemaBreak(string(body), version, prevSchema, curSchema)
	if len(issues) > 0 {
		var b strings.Builder
		for _, i := range issues {
			b.WriteString(i.Format())
			b.WriteByte('\n')
		}
		return fmt.Errorf("release: undescribed runs-store schema change blocks %s:\n%s", version, b.String())
	}
	sparkwing.Info(ctx, "runs-store schema %d -> %d is marked (Breaking) in the changelog; gate passes", prevSchema, curSchema)
	return nil
}

type checkWireBreakJob struct {
	sparkwing.Base
	RepoDir string
	Version sparkwing.Ref[string]
}

func (j *checkWireBreakJob) Work(w *sparkwing.Work) (*sparkwing.WorkStep, error) {
	sparkwing.Step(w, "run", j.run).SafeWithoutDryRun()
	return nil, nil
}

func (j *checkWireBreakJob) run(ctx context.Context) error {
	return checkWireBreak(ctx, j.RepoDir, j.Version.Get(ctx))
}

func checkWireBreak(ctx context.Context, repoDir, version string) error {
	prevTag, err := previousReleaseTag(ctx, repoDir, version)
	if err != nil {
		return fmt.Errorf("release: resolve previous tag for wire gate: %w", err)
	}
	if prevTag == "" {
		sparkwing.Info(ctx, "no previous release tag; skipping wire-surface changelog gate")
		return nil
	}
	cuts, err := wireCutsSince(ctx, repoDir, prevTag)
	if err != nil {
		return fmt.Errorf("release: diff the wire surface against %s: %w", prevTag, err)
	}
	if len(cuts) == 0 {
		sparkwing.Info(ctx, "wire surface added to or unchanged since %s; gate passes", prevTag)
		return nil
	}
	body, err := readChangelog(repoDir)
	if err != nil {
		return fmt.Errorf("release: read CHANGELOG.md: %w", err)
	}
	issues := LintWireBreak(string(body), version, cuts, migrationsFS(repoDir))
	if len(issues) > 0 {
		var b strings.Builder
		for _, i := range issues {
			b.WriteString(i.Format())
			b.WriteByte('\n')
		}
		return fmt.Errorf("release: undeclared wire-format cut blocks %s:\n%s", version, b.String())
	}
	sparkwing.Info(ctx, "wire surface cuts %s since %s and the changelog declares it; gate passes",
		strings.Join(describeCuts(cuts), ", "), prevTag)
	return nil
}

func wireCutsSince(ctx context.Context, repoDir, prevTag string) ([]wireCut, error) {
	states := make([]wireSurfaceState, 0, len(wireSurfaces))
	for _, surface := range wireSurfaces {
		prev, present, err := fileAtTag(ctx, repoDir, prevTag, surface.path)
		if err != nil {
			return nil, err
		}
		if !present {
			sparkwing.Info(ctx, "%s does not exist at %s; nothing to diff", surface.path, prevTag)
			states = append(states, wireSurfaceState{surface: surface})
			continue
		}
		cur, err := os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(surface.path)))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", surface.path, err)
		}
		states = append(states, wireSurfaceState{surface: surface, present: true, prev: prev, cur: string(cur)})
	}
	return wireCuts(states)
}

func fileAtTag(ctx context.Context, repoDir, tag, path string) (body string, present bool, err error) {
	// safety: release discovery reads origin's refs, while job checkouts may omit tags.
	ref := "refs/tags/" + tag
	if _, err := runGitIn(ctx, repoDir, "cat-file", "-e", ref+"^{commit}"); err != nil {
		if _, err := runGitIn(ctx, repoDir, "fetch", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "origin", ref+":"+ref); err != nil {
			return "", false, fmt.Errorf("release tag %s is missing in the job checkout %q and could not be fetched from origin; run git -C %q fetch origin %s:%s, then retry: %w", tag, repoDir, repoDir, ref, ref, err)
		}
	}
	listed, err := runGitIn(ctx, repoDir, "ls-tree", "--name-only", ref, "--", path)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(listed) == "" {
		return "", false, nil
	}
	body, err = runGitIn(ctx, repoDir, "show", ref+":"+path)
	if err != nil {
		return "", false, err
	}
	return body, true, nil
}

func init() {
	sparkwing.Register[ReleaseArgs]("ReleaseCut", func() sparkwing.Pipeline[ReleaseArgs] {
		return &ReleaseCut{Release: Release{homeError: requireReleaseHome(os.Getenv, os.UserHomeDir)}}
	})
	sparkwing.Register[ReleaseArgs]("Release", func() sparkwing.Pipeline[ReleaseArgs] {
		// safety: discovery precedes intake, so a refusal cannot open or migrate the runs store.
		return &Release{homeError: requireReleaseHome(os.Getenv, os.UserHomeDir)}
	})
}
