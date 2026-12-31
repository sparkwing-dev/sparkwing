package main

import (
	"path/filepath"
	"testing"
)

func TestCheckLinks(t *testing.T) {
	for _, tc := range []struct {
		name, source, target string
	}{
		{"changelog fragment", "docs/changes/change.md", "docs/migrations/unreleased/change.md"},
		{"documentation page", "docs/guide.md", "migrations/unreleased/change.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			content := filepath.Join(root, "docs")
			writeRepoFile(t, root, tc.source, "[migration]("+tc.target+"#change)\n")
			if checkLinks(content) {
				t.Fatal("missing migration target must fail")
			}
			writeRepoFile(t, root, "docs/migrations/unreleased/change.md", "## Change\n\nUpdate the configuration.\n")
			if !checkLinks(content) {
				t.Fatal("existing migration target must pass")
			}
		})
	}
}

func TestCheckLinksRequiresAnAnchorToNameAHeading(t *testing.T) {
	const target = "# Guide\n\n## Set `up` a [runner](https://example.test), v1.2\n\n## Notes\n\n## Notes\n\n" +
		"<a id=\"legacy\"></a>\n\n```bash\n# only a comment\n```\n\n~~~~\n~~~\n## still code\n~~~~\n\n## Last\n"
	for link, want := range map[string]bool{
		"target.md#guide":                       true,
		"target.md#set-up-a-runner-v12":         true,
		"target.md#notes":                       true,
		"target.md#notes-1":                     true,
		"target.md#legacy":                      true,
		"target.md#last":                        true,
		"https://example.test/target.md#absent": true,
		"target.md#notes-2":                     false,
		"target.md#absent":                      false,
		"target.md#only-a-comment":              false,
		"target.md#still-code":                  false,
	} {
		for _, source := range []string{"README.md", "docs/page.md"} {
			t.Run(source+" "+link, func(t *testing.T) {
				root := t.TempDir()
				content := filepath.Join(root, "docs")
				writeRepoFile(t, root, "docs/target.md", target)
				writeRepoFile(t, root, "target.md", target)
				writeRepoFile(t, root, source, "See\n[the guide]("+link+").\n")
				got := checkLinks(content)
				if source == "README.md" {
					got = checkAuxDocs(root)
				}
				if got != want {
					t.Errorf("link %q passes = %v, want %v", link, got, want)
				}
			})
		}
	}
}

func TestRepositoryDocLinksNameExistingHeadings(t *testing.T) {
	root := filepath.Join("..", "..")
	if !checkLinks(filepath.Join(root, "docs")) {
		t.Error("docs/ carries a dead link; the output above names it")
	}
	if !checkAuxDocs(root) {
		t.Error("a document outside docs/ fails its checks; the output above names it")
	}
}

func TestCheckLinksLeavesTheseAnchorsUnjudged(t *testing.T) {
	for name, page := range map[string]struct{ source, body string }{
		"sample in a code fence": {"docs/page.md", "```markdown\n[sample](target.md#absent)\n```\n"},
		"changelog fragment":     {"docs/changes/a.md", "[guide](docs/migrations/_unreleased.md#absent)\n"},
		"migration fragment":     {"docs/migrations/unreleased/a.md", "[guide](../_unreleased.md#absent)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeRepoFile(t, root, "docs/target.md", "# Target\n")
			writeRepoFile(t, root, "docs/migrations/_unreleased.md", "# Next\n")
			writeRepoFile(t, root, page.source, page.body)
			if !checkLinks(filepath.Join(root, "docs")) {
				t.Errorf("%s must not be judged", name)
			}
		})
	}
}
