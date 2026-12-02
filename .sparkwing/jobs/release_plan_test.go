package jobs

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

// safety: the isolated cut must finish source verification before preparing release metadata.
var releaseRecipe = []string{
	"check-clean-tree",
	"commit-changelog",
	"discover-version",
	"gate-docs-scrub",
	"gate-schema-changelog",
	"gate-wire-changelog",
	"prepare-changelog",
	"push-tag",
	"release-cut-checks",
	"release-sdk",
	"validate-version",
}

func releasePlan(t *testing.T) pipelineDocument {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)

	plan := inspectPlan(t, func(plan *sparkwing.Plan) error {
		return (&ReleaseCut{}).Plan(context.Background(), plan, ReleaseArgs{Version: "v0.99.0", Commit: "selected"}, sparkwing.RunContext{})
	})
	return plan
}

func TestReleaseCutDiscoveryAllowsDefaultsAndExecutionRequiresSource(t *testing.T) {
	t.Chdir(t.TempDir())
	plan := inspectPlan(t, func(plan *sparkwing.Plan) error {
		return (&ReleaseCut{}).Plan(t.Context(), plan, ReleaseArgs{}, sparkwing.RunContext{})
	})
	mustNode(t, plan, "check-clean-tree")
	if err := (&checkCleanTreeJob{}).run(t.Context()); err == nil || !strings.Contains(err.Error(), "--commit SHA") {
		t.Fatalf("missing source execution refusal: %v", err)
	}
}

func mustNode(t *testing.T, plan pipelineDocument, id string) *jobDocument {
	t.Helper()
	var n *jobDocument
	for _, job := range plan.Jobs {
		if job.ID == id {
			n = &job
			break
		}
	}
	if n == nil {
		t.Fatalf("release plan has no node %q", id)
	}
	return n
}

func ancestors(t *testing.T, plan pipelineDocument, id string) map[string]bool {
	t.Helper()
	seen := map[string]bool{}
	var walk func(string)
	walk = func(cur string) {
		for _, dep := range mustNode(t, plan, cur).Needs {
			if seen[dep] {
				continue
			}
			seen[dep] = true
			walk(dep)
		}
	}
	walk(id)
	return seen
}

func TestReleasePreviewExampleUsesTheReservedRunFlag(t *testing.T) {
	examples := (Release{}).Examples()
	if got := examples[len(examples)-1].Command; got != `SPARKWING_HOME="$(mktemp -d)" sparkwing run release --dry-run` {
		t.Fatalf("preview command = %q", got)
	}
}

func TestReleasePlanIsTheTagRecipeAndNothingElse(t *testing.T) {
	plan := releasePlan(t)

	var got []string
	for _, n := range plan.Jobs {
		got = append(got, n.ID)
	}
	sort.Strings(got)
	if !slices.Equal(got, releaseRecipe) {
		t.Fatalf("release plan nodes = %v, want %v; a release is a tag push, and every check of substance runs in hosted CI on the tagged source", got, releaseRecipe)
	}
}

func TestReleasePlanTagsOnlyAfterTheChangelogCommit(t *testing.T) {
	plan := releasePlan(t)
	if got := mustNode(t, plan, "release-cut-checks").ResultStep; got != "published-docs" {
		t.Errorf("release checks publish %q as their result, want published-docs", got)
	}

	deps := ancestors(t, plan, "push-tag")
	for _, need := range []string{"validate-version", "check-clean-tree", "prepare-changelog", "gate-docs-scrub", "gate-schema-changelog", "gate-wire-changelog", "release-cut-checks", "release-sdk", "commit-changelog"} {
		if !deps[need] {
			t.Errorf("push-tag must depend on %s; the tag has to land on the tree that already carries the release notes", need)
		}
		n := mustNode(t, plan, need)
		if n.ContinueOnError || n.Optional {
			t.Errorf("%s must block push-tag on failure, but is marked ContinueOnError/Optional", need)
		}
	}
}

func TestReleasePlanCommitsOnlyAfterAllGates(t *testing.T) {
	plan := releasePlan(t)
	deps := ancestors(t, plan, "commit-changelog")
	for _, need := range []string{"prepare-changelog", "gate-docs-scrub", "gate-schema-changelog", "gate-wire-changelog", "release-cut-checks"} {
		if !deps[need] {
			t.Errorf("commit-changelog must wait for %s so a failed gate leaves HEAD unchanged", need)
		}
	}
}

func TestReleaseScrubsThePreparedPagesWithoutShort(t *testing.T) {
	plan := releasePlan(t)
	if !ancestors(t, plan, "gate-docs-scrub")["prepare-changelog"] {
		t.Error("gate-docs-scrub must wait for prepare-changelog; it exists to read the rolled-up migration page")
	}
	if strings.Contains(releaseDocsScrubCommand, "-short") || !strings.Contains(releaseDocsScrubCommand, "TestEmbeddedDocsCarryNothingPrivate") {
		t.Errorf("release scrub command %q must run the embedded docs scrub without -short, which skips it", releaseDocsScrubCommand)
	}
}

func TestReleaseDocsScrubFailsTheCutWhenTheScrubFails(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		fails      bool
	}{
		{"private text", `t.Fatal("docs page carries /home/user")`, true},
		{"clean pages", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			writeGoFile(t, filepath.Join(repo, "go.mod"), "module fixture\n\ngo 1.25\n")
			writeGoFile(t, filepath.Join(repo, "pkg", "docs", "scrub_test.go"),
				"package docs\nimport \"testing\"\nfunc TestEmbeddedDocsCarryNothingPrivate(t *testing.T) {"+tc.body+"}\n")
			err := (&checkReleaseDocsScrubJob{RepoDir: repo}).run(newTestContext(t))
			if tc.fails != (err != nil) {
				t.Fatalf("scrub job error = %v, want failure %v", err, tc.fails)
			}
			if tc.fails && !strings.Contains(err.Error(), "release docs-scrub") {
				t.Fatalf("scrub failure %q does not name the release check", err)
			}
		})
	}
}

func TestReleaseCutChecksJudgeTheTreeBeforeTheChangelogCommit(t *testing.T) {
	plan := releasePlan(t)

	if !ancestors(t, plan, "prepare-changelog")["release-cut-checks"] {
		t.Error("prepare-changelog must wait on release-cut-checks; a commit landing under a running lint or suite changes the tree it is reading")
	}
	if ancestors(t, plan, "release-cut-checks")["prepare-changelog"] {
		t.Error("the cut's checks wait on the commit they exist to precede")
	}
}

func TestReleasePlanValidatesTheVersionBeforeTouchingTheTree(t *testing.T) {
	plan := releasePlan(t)

	deps := ancestors(t, plan, "prepare-changelog")
	for _, need := range []string{"validate-version", "check-clean-tree"} {
		if !deps[need] {
			t.Errorf("prepare-changelog must depend on %s so a refused version leaves HEAD unchanged", need)
		}
	}
	if ancestors(t, plan, "validate-version")["prepare-changelog"] {
		t.Error("validate-version must not wait for the commit it exists to precede")
	}
}

func TestRequireAheadOfNewestTag(t *testing.T) {
	cases := []struct {
		name    string
		version string
		newest  string
		wantErr bool
	}{
		{name: "first release", version: "v0.1.0", newest: ""},
		{name: "patch ahead", version: "v0.50.4", newest: "v0.50.3"},
		{name: "minor ahead", version: "v0.51.0", newest: "v0.50.3"},
		{name: "equal", version: "v0.50.3", newest: "v0.50.3", wantErr: true},
		{name: "behind", version: "v0.50.2", newest: "v0.50.3", wantErr: true},
		{name: "behind by minor", version: "v0.49.9", newest: "v0.50.0", wantErr: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := requireAheadOfNewestTag(c.version, c.newest)
			if (err != nil) != c.wantErr {
				t.Fatalf("requireAheadOfNewestTag(%q, %q) = %v, wantErr %v", c.version, c.newest, err, c.wantErr)
			}
		})
	}
}

func TestReleaseTagGrammarIsTheOneGrammar(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(filepath.Join(root, "bin", "check-release-tag-order.sh"))
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "release.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	expression := strings.TrimPrefix(strings.TrimSuffix(releaseTagGrammar.String(), "$"), "^")
	if !strings.Contains(string(script), expression) {
		t.Errorf("bin/check-release-tag-order.sh does not carry the grammar %s", expression)
	}
	if !strings.Contains(string(workflow), expression) {
		t.Errorf(".github/workflows/release.yaml does not carry the grammar %s", expression)
	}
}

func TestReleaseTagGrammarAndThePreV1Lock(t *testing.T) {
	cases := []struct {
		name      string
		version   string
		wantShape bool
		wantLine  bool
		wantCut   bool
	}{
		{name: "stable", version: "v0.50.4", wantShape: true, wantLine: true, wantCut: true},
		{name: "prerelease", version: "v0.50.4-rc.1", wantShape: true, wantLine: true},
		{name: "build metadata", version: "v0.50.4+deadbeef"},
		{name: "leading zeros", version: "v0.50.04"},
		{name: "two fields", version: "v0.50"},
		{name: "no v prefix", version: "0.50.4"},
		{name: "retracted v1 tombstone", version: "v1.6.1", wantShape: true},
		{name: "v1 and above", version: "v1.0.0", wantShape: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := isReleaseTagShape(c.version); got != c.wantShape {
				t.Errorf("isReleaseTagShape(%q) = %v, want %v", c.version, got, c.wantShape)
			}
			if got := validateReleaseVersion(c.version) == nil; got != c.wantCut {
				t.Errorf("validateReleaseVersion(%q) accepted = %v, want %v", c.version, got, c.wantCut)
			}
			inHighest := highestReleaseTag([]string{c.version}) == c.version
			if inHighest != c.wantLine {
				t.Errorf("highestReleaseTag counts %q = %v, want %v; the newest tag must be what the workflow calls the newest tag", c.version, inHighest, c.wantLine)
			}
		})
	}
}

func TestPreviousReleaseTagIsNotTheReleaseBeingCut(t *testing.T) {
	tags := []string{"v0.50.2", "v0.50.3", "v0.50.4"}
	if got := highestReleaseTag(tags); got != "v0.50.4" {
		t.Fatalf("highestReleaseTag = %q, want v0.50.4", got)
	}
	trimmed := slices.DeleteFunc(slices.Clone(tags), func(t string) bool { return t == "v0.50.4" })
	if got := highestReleaseTag(trimmed); got != "v0.50.3" {
		t.Fatalf("previous tag = %q, want v0.50.3; the schema and wire gates would diff a release against itself", got)
	}
}

func TestReleaseRecipesNameTheRiskFlagRunAccepts(t *testing.T) {
	removed := regexp.MustCompile(`--sw-allow(\s|=)`)
	for _, ex := range (Release{}).Examples() {
		if removed.MatchString(ex.Command + " ") {
			t.Errorf("release example %q names --sw-allow; use --allow-risk", ex.Command)
		}
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := os.ReadFile(filepath.Join(root, "DELIVERY.md"))
	if err != nil {
		t.Fatal(err)
	}
	if loc := removed.FindIndex(delivery); loc != nil {
		t.Errorf("DELIVERY.md names --sw-allow at byte %d; use --allow-risk", loc[0])
	}
}

func TestPipelineExamplesPassPipelineFlagsAfterTheSeparator(t *testing.T) {
	runFlags := map[string]bool{"-o": true, "--output": true, "-C": true, "--checkout": true, "-h": true, "--help": true, "--help-all": true, "-v": true}
	for _, name := range []string{"publish", "route", "profile", "agent", "cache-from", "pause-before", "pause-after", "pause-on-failure", "ref", "pipeline-ref", "detach", "workers", "idempotency-key", "request-id", "verbose", "start-at", "stop-at", "only", "no-memo", "priority", "no-update", "no-bincache", "hash-all-files", "allow-unadmitted", "dry-run", "allow-risk", "index", "run-handle-file"} {
		runFlags["--"+name] = true
	}
	command := regexp.MustCompile(`Command:\s*"((?:[^"\\]|\\.)*)"`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range command.FindAllStringSubmatch(string(src), -1) {
			_, run, ok := strings.Cut(m[1], "sparkwing run ")
			if !ok {
				continue
			}
			for _, tok := range strings.Fields(run)[1:] {
				if tok == "--" {
					break
				}
				flag, _, _ := strings.Cut(tok, "=")
				if strings.HasPrefix(tok, "-") && !runFlags[flag] {
					t.Errorf("%s: example %q passes %s before --", file, m[1], tok)
				}
			}
		}
	}
}
