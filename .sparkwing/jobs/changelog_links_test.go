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
		"_unreleased.md": &fstest.MapFile{Data: []byte("# Project manifests use YAML\n\ntext\n")},
	}
	body := "## [Unreleased]\n### Changed\n\n" +
		"- **development (Breaking):** manifests move. See [migration](docs/migrations/_unreleased.md#project-manifests-use-yaml).\n"
	if got := LintChangelog(body, guides); len(got) != 0 {
		t.Errorf("issues = %v, want none: an anchor resolves off an H1 as readily as an H2", categories(got))
	}
}

func TestMigrationAnchor_StillReportsOneNoHeadingMatches(t *testing.T) {
	guides := fstest.MapFS{
		"_unreleased.md": &fstest.MapFile{Data: []byte("# Project manifests use YAML\n\ntext\n")},
	}
	body := "## [Unreleased]\n### Changed\n\n" +
		"- **development (Breaking):** manifests move. See [migration](docs/migrations/_unreleased.md#a-section-nobody-wrote).\n"
	got := LintChangelog(body, guides)
	if len(got) != 1 || got[0].Category != "missing-migration-anchor" {
		t.Fatalf("issues = %v, want one missing-migration-anchor", categories(got))
	}
}

func TestLintUnreleasedRelativeLinksResolvesTargetsFromTheRepositoryRoot(t *testing.T) {
	repo := fstest.MapFS{
		"docs/caching.md":                &fstest.MapFile{Data: []byte("# Caching\n")},
		"docs/migrations/_unreleased.md": &fstest.MapFile{Data: []byte("# Unreleased\n")},
		"VERSIONING.md":                  &fstest.MapFile{Data: []byte("# Versioning\n")},
	}
	for _, tc := range []struct {
		line    string
		flagged bool
	}{
		{"[a](../migrations/_unreleased.md#x)", true},
		{"![i](./img.png)", true},
		{`[a](../x.md "title")`, true},
		{"[a](<../x.md>)", true},
		{"[a]: ../x.md", true},
		{"[a](migrations/x.md)", true},
		{"`[a](../code)` in a code span", false},
		{"[a](docs/migrations/_unreleased.md#x)", false},
		{"[a](docs/caching.md#caching)", false},
		{"[a](VERSIONING.md)", false},
		{"[a](/docs/caching.md)", false},
		{"[a](https://example.com/x)", false},
		{"[a](#anchor)", false},
	} {
		entry := "- **cli:** " + tc.line
		if strings.HasPrefix(tc.line, "[a]:") {
			entry = tc.line
		}
		body := "# Changelog\n\n## [Unreleased]\n\n" + entry + "\n\n## [v1.0.0] - 2026-01-01\n\n- **cli:** Old [link](../old.md).\n"
		got := LintUnreleasedRelativeLinks(body, repo)
		if tc.flagged && (len(got) != 1 || got[0].Line != 5 || !strings.Contains(got[0].Message, "use a repository path such as docs/...")) {
			t.Errorf("%s: issues %+v, want one on line 5 asking for a repository path", tc.line, got)
		}
		if !tc.flagged && len(got) != 0 {
			t.Errorf("%s: issues %+v, want none", tc.line, got)
		}
	}
	fenced := "# Changelog\n\n## [Unreleased]\n\n```markdown\n[a](../x.md)\n```\n"
	if got := LintUnreleasedRelativeLinks(fenced, repo); len(got) != 0 {
		t.Errorf("a link inside a fenced block was reported: %+v", got)
	}
}

func TestMigrationLinkUnderUnreleasedMustNameTheUnreleasedGuide(t *testing.T) {
	guides := fstest.MapFS{"one-topic.md": &fstest.MapFile{Data: []byte("## Manifests move\n\ntext\n")}}
	body := "## [Unreleased]\n### Changed\n\n" +
		"- **development (Breaking):** manifests move. See [migration](docs/migrations/one-topic.md#manifests-move).\n"
	got := LintChangelog(body, guides)
	if len(got) != 1 || got[0].Category != "version-mismatch" || !strings.Contains(got[0].Message, "_unreleased.md") {
		t.Fatalf("issues = %v, want the guide the release check asks for", formatAllIssues(got))
	}
}
