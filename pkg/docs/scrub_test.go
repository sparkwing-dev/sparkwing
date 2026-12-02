package docs_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/docs"
)

var scrubPatterns = []struct {
	name    string
	pattern *regexp.Regexp
	why     string
}{
	{
		"ticket identifier", regexp.MustCompile(`(?i)\bBW-\d+\b`),
		"a page that cites a ticket is not self-contained; a reader outside the tracker cannot follow it",
	},
	{
		"absolute home directory", regexp.MustCompile(`/(?:Users|home)/[a-z][a-z0-9_.-]*`),
		"names a path on somebody's machine, and usually the account name with it; write ~ or $HOME instead",
	},
	{
		"tailnet host", regexp.MustCompile(`[a-z0-9-]+\.ts\.net\b`),
		"names a host on a private network",
	},
	{
		"private hostname", regexp.MustCompile(`\b[a-z0-9-]+\.(?:internal|lan|home\.arpa)\.?(?:[^a-z0-9.-]|$)`),
		"names a host that only resolves inside one network",
	},
	{
		"AWS access key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		"a credential",
	},
	{
		"GitHub token", regexp.MustCompile(`\b(?:gh[pour]_[A-Za-z0-9]{20,}\b|ghs_[A-Za-z0-9_.-]{20,})`),
		"a credential",
	},
	{
		"API key", regexp.MustCompile(`\bsk-[A-Za-z0-9]{20,}\b`),
		"a credential",
	},
	{
		"private key block", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
		"a credential",
	},
	{
		"internal sibling tool",
		regexp.MustCompile(`\b(?:bitwing|dowing|flockwing|overwing|pulsewing|sidewing|stormwing|workwing|xwing)\b`),
		"names a tool the reader has no access to, so the page stops being self-contained",
	},
}

var knownScrubHits = map[string][]string{}

// safety: a failing scrub writes to shared run logs, so a credential hit shows only its first four characters.
func scrubShown(why, hit string) string {
	if why != "a credential" || len(hit) <= 4 {
		return hit
	}
	return hit[:4] + "[redacted]"
}

func TestScrubFindingsRedactCredentials(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1", 18)
	if shown := scrubShown("a credential", token); strings.Contains(shown, token[4:]) {
		t.Errorf("credential finding shows %q", shown)
	}
	if shown := scrubShown("names a host on a private network", "box.ts.net"); shown != "box.ts.net" {
		t.Errorf("non-credential finding shows %q, want the hit itself", shown)
	}
}

func TestEmbeddedDocsCarryNothingPrivate(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: 0.5s of real work; the fast class runs under -short")
	}
	pages := docs.List()
	if len(pages) == 0 {
		t.Fatal("no docs embedded, so this check reads nothing")
	}
	for _, e := range pages {
		body, err := docs.ReadRaw(e.Slug)
		if err != nil {
			t.Fatalf("read %s: %v", e.Slug, err)
		}
		allowed := knownScrubHits[e.Slug]
		for _, p := range scrubPatterns {
			for _, hit := range p.pattern.FindAllString(body, -1) {
				if containsFold(allowed, hit) {
					continue
				}
				t.Errorf("docs page %q carries %q -- %s: %s", e.Slug, scrubShown(p.why, hit), p.name, p.why)
			}
		}
	}
}

// safety: fragments reach the embedded pages only when a release cut rolls them up, so they are scrubbed in source
// and mirror form before any roll-up; knownScrubHits keys them by slug, such as changes/<name>.
func TestUnreleasedFragmentsCarryNothingPrivate(t *testing.T) {
	sources := filepath.Join("..", "..", "docs")
	if _, err := os.Stat(sources); err != nil {
		t.Fatalf("the docs sources are not beside this package, so this check reads nothing: %v", err)
	}
	for _, root := range []string{sources, "mirror"} {
		for _, dir := range []string{"changes", "migrations/unreleased"} {
			files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(dir), "*.md"))
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				body, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				slug := dir + "/" + strings.TrimSuffix(filepath.Base(file), ".md")
				for _, p := range scrubPatterns {
					for _, hit := range p.pattern.FindAllString(string(body), -1) {
						if containsFold(knownScrubHits[slug], hit) {
							continue
						}
						t.Errorf("fragment %s carries %q -- %s: %s", filepath.ToSlash(file), scrubShown(p.why, hit), p.name, p.why)
					}
				}
			}
		}
	}
}

func TestEveryRecordedScrubHitStillAppears(t *testing.T) {
	for slug, hits := range knownScrubHits {
		body, err := docs.ReadRaw(slug)
		if err != nil {
			t.Errorf("knownScrubHits names page %q, which is not in the set", slug)
			continue
		}
		for _, hit := range hits {
			if !strings.Contains(strings.ToLower(body), strings.ToLower(hit)) {
				t.Errorf("page %q no longer carries %q; drop it from knownScrubHits", slug, hit)
			}
		}
	}
}

// safety: split so the tracker-ID sweep does not charge this file.
const ticketKeyFixture = "BW" + "-1234"

func TestScrubPatternsMatchWhatTheyClaimTo(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		match bool
	}{
		{"ticket id", "see " + ticketKeyFixture + " for context", true},
		{"a version is not a ticket id", "released in v0.22.0", false},
		{"an http code is not a ticket id", "returns HTTP-404", false},
		{"a date format is not a ticket id", "timestamps are RFC-3339", false},
		{"home path", "at /Users/someone/code/x", true},
		{"linux home path", "at /home/someone/.config", true},
		{"a tilde path is fine", "at ~/.config/sparkwing", false},
		{"tailnet host", "reach it at box-1.tail1234.ts.net", true},
		{"private hostname", "point it at runner.internal", true},
		{"private hostname ending a sentence", "point it at runner.internal.", true},
		{"an OpenAPI component path is not a hostname", "components.schemas.internal.controllerwire.JobSizing", false},
		{"kubernetes service dns is public knowledge", "svc.cluster.local", false},
		{"aws key", "AKIAIOSFODNN7EXAMPLE", true},
		{"github token", "ghp_abcdefghijklmnopqrstuvwxyz0123456789", true},
		{"stateless GitHub installation token", "ghs_123_" + strings.Repeat("aB1_-.", 85) + "xy", true},
		{"private key", "-----BEGIN RSA PRIVATE KEY-----", true},
		{"sibling tool", "for Makefile-style work use dowing", true},
		{"sparkwing's own daemon is not a sibling", "the sparkwing wingd daemon", false},
		{"the product's own name is not a sibling", "run sparkwing run build", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matched := false
			for _, p := range scrubPatterns {
				if p.pattern.MatchString(tc.text) {
					matched = true
					break
				}
			}
			if matched != tc.match {
				t.Errorf("%q matched=%v, want %v", tc.text, matched, tc.match)
			}
		})
	}
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}
