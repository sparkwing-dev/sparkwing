package jobs

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	docs "github.com/sparkwing-dev/sparkwing/pkg/docs"
)

func TestLintChangelog_Dedupe_Clean(t *testing.T) {
	body := `# Changelog

## [Unreleased]

### Added

- **sdk:** Foo

### Changed

- **cli:** Bar

### Fixed

- **runner:** Baz
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues, got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Dedupe_DuplicateAdded(t *testing.T) {
	body := `# Changelog

## [Unreleased]

### Added

- **sdk:** First

### Changed

- **cli:** Mid

### Added

- **runner:** Second
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %v", len(issues), formatAllIssues(issues))
	}
	i := issues[0]
	if i.Category != "duplicate-heading" {
		t.Errorf("category: got %q want duplicate-heading", i.Category)
	}
	if i.Line != 13 {
		t.Errorf("line: got %d want 13 (the second ### Added)", i.Line)
	}
	if !strings.Contains(i.Message, "appears more than once in [Unreleased]") {
		t.Errorf("message missing section context: %q", i.Message)
	}
	if !strings.Contains(i.Message, "first at line 5") {
		t.Errorf("message missing first-occurrence line: %q", i.Message)
	}
	if !strings.Contains(i.Message, "docs/changes/<slug>.md") {
		t.Errorf("message does not name the fix command: %q", i.Message)
	}
}

func TestLintChangelog_Dedupe_MultipleCategoriesDuplicated(t *testing.T) {
	body := `## [Unreleased]

### Added

- **a:** x

### Changed

- **b:** y

### Added

- **c:** z

### Changed

- **d:** w
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 2 {
		t.Fatalf("expected 2 dedupe issues, got %d: %v", len(issues), formatAllIssues(issues))
	}
	if issues[0].Category != "duplicate-heading" || issues[1].Category != "duplicate-heading" {
		t.Errorf("both should be duplicate-heading, got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Dedupe_SameNameAcrossSectionsIsFine(t *testing.T) {
	body := `## [Unreleased]

### Added

- **a:** new thing

## [v0.3.0] - 2026-05-20

### Added

- **b:** old thing
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues; ### Added in two different sections is legitimate. Got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Dedupe_UnknownCategoryNotFlagged(t *testing.T) {
	body := `## [Unreleased]

### Notes

Some prose.

### Notes

More prose.
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d", len(issues))
	}
	if issues[0].Category != "duplicate-heading" {
		t.Errorf("category: got %q", issues[0].Category)
	}
}

func TestLintChangelog_Dedupe_CaseSensitivity(t *testing.T) {
	body := `## [Unreleased]

### Added

- **a:** x

### added

- **b:** y
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 0 {
		t.Fatalf("### Added vs ### added are distinct; expected 0 issues, got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Breaking_VersionedSection_LinkResolves(t *testing.T) {
	body := `## [v0.4.0] - 2026-05-20

### Changed

- **sdk (Breaking):** ` + "`Needs(...any)`" + ` replaced with ` + "`Needs(...Dep)`" + `.
  See [migration guide](docs/migrations/v0.4.0.md#typed-dep-interface).
`
	migrations := fstest.MapFS{
		"v0.4.0.md": &fstest.MapFile{Data: []byte(`# Migrating to v0.4.0

## Typed Dep interface

Before/after content.
`)},
	}
	issues := LintChangelog(body, migrations)
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues, got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Breaking_VersionedSection_NeedsNoLink(t *testing.T) {
	body := `## [v0.4.0] - 2026-05-20

### Changed

- **sdk (Breaking):** Needs(...any) replaced with Needs(...Dep).
`
	if issues := LintChangelog(body, fstest.MapFS{}); len(issues) != 0 {
		t.Fatalf("a (Breaking) entry with no guide link should pass, got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Breaking_VersionMismatch(t *testing.T) {
	body := `## [v0.4.0] - 2026-05-20

### Changed

- **sdk (Breaking):** Foo.
  See [migration guide](docs/migrations/v0.5.0.md#foo).
`
	migrations := fstest.MapFS{
		"v0.5.0.md": &fstest.MapFile{Data: []byte("# Migrating to v0.5.0\n\n## Foo\n")},
	}
	issues := LintChangelog(body, migrations)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %v", len(issues), formatAllIssues(issues))
	}
	if issues[0].Category != "version-mismatch" {
		t.Errorf("category: got %q", issues[0].Category)
	}
	if !strings.Contains(issues[0].Message, "v0.5.0") || !strings.Contains(issues[0].Message, "v0.4.0") {
		t.Errorf("message should name both versions, got %q", issues[0].Message)
	}
}

func TestLintChangelog_Breaking_MissingAnchor_ListsAvailable(t *testing.T) {
	body := `## [v0.4.0] - 2026-05-20

### Changed

- **sdk (Breaking):** Foo.
  See [migration guide](docs/migrations/v0.4.0.md#nonexistent).
`
	migrations := fstest.MapFS{
		"v0.4.0.md": &fstest.MapFile{Data: []byte(`# Migrating to v0.4.0

## Typed Dep interface

stuff

## CacheOptions rename

more stuff
`)},
	}
	issues := LintChangelog(body, migrations)
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %v", len(issues), formatAllIssues(issues))
	}
	if issues[0].Category != "missing-migration-anchor" {
		t.Errorf("category: got %q", issues[0].Category)
	}
	if !strings.Contains(issues[0].Message, "#typed-dep-interface") {
		t.Errorf("message missing #typed-dep-interface in available list: %q", issues[0].Message)
	}
	if !strings.Contains(issues[0].Message, "#cacheoptions-rename") {
		t.Errorf("message missing #cacheoptions-rename in available list: %q", issues[0].Message)
	}
}

func TestLintChangelog_Breaking_MissingFile(t *testing.T) {
	body := `## [v0.4.0] - 2026-05-20

### Changed

- **sdk (Breaking):** Foo.
  See [migration guide](docs/migrations/v0.4.0.md#foo).
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %v", len(issues), formatAllIssues(issues))
	}
	if issues[0].Category != "missing-migration-file" {
		t.Errorf("category: got %q", issues[0].Category)
	}
}

func TestLintChangelog_Breaking_Unreleased_NonSDKNoLinkIsOK(t *testing.T) {
	body := `## [Unreleased]

### Changed

- **cli (Breaking):** Foo. The migration guide gets generated at release time.
`
	issues := LintChangelog(body, fstest.MapFS{})
	if len(issues) != 0 {
		t.Fatalf("expected 0 issues (Unreleased non-SDK breaking-without-link is allowed), got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Breaking_Unreleased_LinkResolvesInTheUnreleasedGuide(t *testing.T) {
	body := `## [Unreleased]

### Changed

- **sdk (Breaking):** Foo.
  See [migration guide](docs/migrations/_unreleased.md#foo).
`
	guide := fstest.MapFS{"_unreleased.md": &fstest.MapFile{Data: []byte("# Next\n\n## Foo\n")}}
	if issues := LintChangelog(body, guide); len(issues) != 0 {
		t.Fatalf("expected 0 issues, got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_Breaking_Unreleased_ReportsAnAnchorTheUnreleasedGuideLacks(t *testing.T) {
	body := `## [Unreleased]

### Changed

- **sdk (Breaking):** Foo.
  See [migration guide](docs/migrations/_unreleased.md#foo).
`
	guide := fstest.MapFS{"_unreleased.md": &fstest.MapFile{Data: []byte("# Next\n\n## Bar\n")}}
	issues := LintChangelog(body, guide)
	if len(issues) != 1 || issues[0].Category != "missing-migration-anchor" {
		t.Fatalf("expected one missing-migration-anchor issue, got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_NonBreaking_LinkAllowedNotRequired(t *testing.T) {
	body := `## [v0.4.0] - 2026-05-20

### Added

- **sdk:** New feature. See [docs](docs/migrations/v0.4.0.md#some-anchor) for context.

### Changed

- **cli:** Tweaked help text.
`
	migrations := fstest.MapFS{
		"v0.4.0.md": &fstest.MapFile{Data: []byte("# v0.4.0\n\n## Some anchor\n")},
	}
	issues := LintChangelog(body, migrations)
	if len(issues) != 0 {
		t.Fatalf("non-breaking entries shouldn't require links and links shouldn't fail; got %v", formatAllIssues(issues))
	}
}

func TestLintChangelog_BreakingInProseNotInTitleLine_Ignored(t *testing.T) {
	body := `## [v0.4.0] - 2026-05-20

### Changed

- **sdk:** Some non-breaking change.
  The follow-up sentence mentions (Breaking) just as prose.
`
	migrations := fstest.MapFS{
		"v0.4.0.md": &fstest.MapFile{Data: []byte("# v0.4.0\n")},
	}
	issues := LintChangelog(body, migrations)
	if len(issues) != 0 {
		t.Fatalf("`(Breaking)` only counts in the title-line scope prefix; got %v", formatAllIssues(issues))
	}
}

func TestSlugifyHeading(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Typed Dep interface", "typed-dep-interface"},
		{"CacheOptions rename", "cacheoptions-rename"},
		{"Two   Spaces", "two---spaces"},
		{"Drops Punctuation, Like Commas.", "drops-punctuation-like-commas"},
		{"underscores_are_kept_and-hyphens-too", "underscores_are_kept_and-hyphens-too"},
		{"Already-Lower 123", "already-lower-123"},
		{"`Needs(...any)`→`Needs(...Dep)`", "needsanyneedsdep"},
	}
	for _, c := range cases {
		got := docs.MigrationAnchor(c.in)
		if got != c.want {
			t.Errorf("docs.MigrationAnchor(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func formatAllIssues(issues []ChangelogIssue) []string {
	out := make([]string, len(issues))
	for i, x := range issues {
		out[i] = x.Format()
	}
	return out
}

func TestRepositoryChangelogLintsClean(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckChangelogLint(context.Background(), root); err != nil {
		t.Fatalf("the gate, lint and release cut all refuse this changelog:\n%v", err)
	}
}

func TestMigrationLinksReportAMalformedFragment(t *testing.T) {
	body := `## [Unreleased]

### Changed

- **wire (Breaking):** Drop stats_reset.
  See [migration guide](docs/migrations/_unreleased.md#foo).
`
	guide := fstest.MapFS{
		"_unreleased.md":    {Data: []byte("# Next\n")},
		"unreleased/foo.md": {Data: []byte("## Foo\n\nOne.\n")},
		"unreleased/dup.md": {Data: []byte("## Foo\n\nTwo.\n")},
	}
	for name, issues := range map[string][]ChangelogIssue{
		"changelog": LintChangelog(body, guide),
		"wire":      LintWireBreak(body, "v0.41.0", []wireCut{statsResetCut}, guide),
	} {
		t.Run(name, func(t *testing.T) {
			text := strings.Join(formatAllIssues(issues), "\n")
			for _, want := range []string{"invalid-migration-guide", "docs/migrations/unreleased/*.md", "duplicate migration heading"} {
				if !strings.Contains(text, want) {
					t.Errorf("lint = %s; want it to contain %q", text, want)
				}
			}
		})
	}
}
