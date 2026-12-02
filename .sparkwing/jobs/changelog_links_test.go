package jobs

import (
	"strings"
	"testing"
	"testing/fstest"
)

func linkFS() fstest.MapFS {
	return fstest.MapFS{
		"docs/caching.md": &fstest.MapFile{Data: []byte("# Caching\n\n## Shared cache reads\n\ntext\n")},
	}
}

func categories(issues []ChangelogIssue) []string {
	var out []string
	for _, i := range issues {
		out = append(out, i.Category)
	}
	return out
}

func TestLintChangelogDocLinks_AcceptsALiveFileAndAnchor(t *testing.T) {
	body := "- **cache:** see [the guide](docs/caching.md#shared-cache-reads).\n"
	if got := LintChangelogDocLinks(body, linkFS()); len(got) != 0 {
		t.Errorf("issues = %v, want none", categories(got))
	}
}

func TestLintChangelogDocLinks_ReportsAMissingFile(t *testing.T) {
	body := "- **run:** see [the contract](docs/box-slot-lockfile-contract.md).\n"
	got := LintChangelogDocLinks(body, linkFS())
	if len(got) != 1 || got[0].Category != deadDocLinkCategory {
		t.Fatalf("issues = %v, want one %s", categories(got), deadDocLinkCategory)
	}
	if !strings.Contains(got[0].Message, "box-slot-lockfile-contract.md") {
		t.Errorf("message = %q, want it to name the missing file", got[0].Message)
	}
}

func TestLintChangelogDocLinks_ReportsAnAnchorNoHeadingMatches(t *testing.T) {
	body := "- **cache:** see [the guide](docs/caching.md#reservations-that-never-existed).\n"
	got := LintChangelogDocLinks(body, linkFS())
	if len(got) != 1 {
		t.Fatalf("issues = %v, want exactly one", categories(got))
	}
}

func TestLintChangelogDocLinks_LeavesMigrationLinksToTheBreakingEntryCheck(t *testing.T) {
	body := "- **cli (Breaking):** see [migration](docs/migrations/v9.9.9.md#gone).\n"
	if got := LintChangelogDocLinks(body, linkFS()); len(got) != 0 {
		t.Errorf("issues = %v, want none: migration links belong to the breaking-entry check", categories(got))
	}
}

func TestMigrationAnchor_ResolvesOffAnyHeadingLevel(t *testing.T) {
	guides := fstest.MapFS{
		"one-topic.md": &fstest.MapFile{Data: []byte("# Project manifests use YAML\n\ntext\n")},
	}
	body := "## [Unreleased]\n### Changed\n\n" +
		"- **development (Breaking):** manifests move. See [migration](docs/migrations/one-topic.md#project-manifests-use-yaml).\n"
	if got := LintChangelog(body, guides); len(got) != 0 {
		t.Errorf("issues = %v, want none: an anchor resolves off an H1 as readily as an H2", categories(got))
	}
}

func TestMigrationAnchor_StillReportsOneNoHeadingMatches(t *testing.T) {
	guides := fstest.MapFS{
		"one-topic.md": &fstest.MapFile{Data: []byte("# Project manifests use YAML\n\ntext\n")},
	}
	body := "## [Unreleased]\n### Changed\n\n" +
		"- **development (Breaking):** manifests move. See [migration](docs/migrations/one-topic.md#a-section-nobody-wrote).\n"
	got := LintChangelog(body, guides)
	if len(got) != 1 || got[0].Category != "missing-migration-anchor" {
		t.Fatalf("issues = %v, want one missing-migration-anchor", categories(got))
	}
}

func TestLintUnreleasedRelativeLinks_ReportsOnlyUnreleasedRelativeTargets(t *testing.T) {
	body := "# Changelog\n\n## [Unreleased]\n\n- **store:** See the [guide](../migrations/_unreleased.md#a) and [this](./x.md).\n" +
		"- **cli:** See the [guide](docs/migrations/_unreleased.md#b).\n\n## [v1.0.0] - 2026-01-01\n\n- **cli:** Old [link](../old.md).\n"
	got := LintUnreleasedRelativeLinks(body)
	if len(got) != 2 || got[0].Line != 5 || got[1].Line != 5 || !strings.Contains(got[0].Message, "../migrations/_unreleased.md#a") ||
		!strings.Contains(got[0].Message, "use a docs/... path") || !strings.Contains(got[1].Message, "./x.md") {
		t.Fatalf("relative links in the Unreleased section = %+v, want the two on line 5 only", got)
	}
}
