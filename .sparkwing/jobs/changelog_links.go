package jobs

import (
	"bufio"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	docs "github.com/sparkwing-dev/sparkwing/pkg/docs"
)

const deadDocLinkCategory = "dead-docs-link"

// safety: CHANGELOG.md sits at the repository root, so a repo-relative doc
// target always starts at docs/.
var docLinkRe = regexp.MustCompile(`\]\((docs/[^)\s]+)\)`)

var headingRe = regexp.MustCompile(`^#{1,6}\s+(.+)$`)

// LintChangelogDocLinks reports every repository-relative documentation link in
// the changelog whose file is gone or whose anchor matches no heading in it.
// Links under docs/migrations/ are excluded: the breaking-entry check owns
// those and reports them against the release policy rather than as dead links.
func LintChangelogDocLinks(body string, repo fs.FS) []ChangelogIssue {
	var issues []ChangelogIssue
	headings := map[string][]string{}
	missing := map[string]bool{}

	scanner := bufio.NewScanner(strings.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for line := 1; scanner.Scan(); line++ {
		for _, m := range docLinkRe.FindAllStringSubmatch(scanner.Text(), -1) {
			path, anchor, _ := strings.Cut(m[1], "#")
			if strings.HasPrefix(path, "docs/migrations/") {
				continue
			}
			if _, seen := headings[path]; !seen && !missing[path] {
				found, exists := readDocHeadings(repo, path)
				if exists {
					headings[path] = found
				} else {
					missing[path] = true
				}
			}
			if missing[path] {
				issues = append(issues, ChangelogIssue{
					Line:     line,
					Category: deadDocLinkCategory,
					Message:  fmt.Sprintf("links to %s but the file does not exist", path),
				})
				continue
			}
			if anchor == "" {
				continue
			}
			if !anchorInHeadings(anchor, headings[path]) {
				issues = append(issues, ChangelogIssue{
					Line:     line,
					Category: deadDocLinkCategory,
					Message: fmt.Sprintf("links to %s#%s but that anchor matches no heading in the file; available headings: %s",
						path, anchor, formatAnchorList(headings[path])),
				})
			}
		}
	}
	sortIssues(issues)
	return issues
}

const relativeUnreleasedLinkCategory = "relative-unreleased-link"

// safety: the release cut copies fragments verbatim into the root CHANGELOG.md and repoints only
// docs/migrations/_unreleased.md links, so every local target in an unreleased entry must resolve from the root.
var (
	inlineLinkRe = regexp.MustCompile(`\]\(\s*(<[^>]*>|[^)\s]+)(?:\s+"[^"]*")?\s*\)`)
	refLinkRe    = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:\s*(<[^>]*>|\S+)`)
	codeSpanRe   = regexp.MustCompile("`[^`]*`")
	urlSchemeRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

// LintUnreleasedRelativeLinks reports every local link in the Unreleased section, where collected fragments land,
// whose target does not exist from the repository root. Code spans and fenced blocks are not links.
func LintUnreleasedRelativeLinks(body string, repo fs.FS) []ChangelogIssue {
	var issues []ChangelogIssue
	for _, section := range docs.ParseChangelog(body) {
		if !strings.EqualFold(section.Version, "Unreleased") {
			continue
		}
		fenced := false
		for i, text := range strings.Split(body[section.Start:section.End], "\n") {
			if strings.HasPrefix(strings.TrimSpace(text), "```") {
				fenced = !fenced
				continue
			}
			if fenced {
				continue
			}
			text = codeSpanRe.ReplaceAllString(text, "")
			var targets []string
			for _, m := range inlineLinkRe.FindAllStringSubmatch(text, -1) {
				targets = append(targets, m[1])
			}
			if m := refLinkRe.FindStringSubmatch(text); m != nil {
				targets = append(targets, m[1])
			}
			for _, target := range targets {
				if !unreleasedTargetResolves(strings.Trim(target, "<>"), repo) {
					issues = append(issues, ChangelogIssue{
						Line:     section.StartLine + i,
						Category: relativeUnreleasedLinkCategory,
						Message: fmt.Sprintf("links to %s, which does not resolve from the repository root where the release "+
							"copies this entry; use a repository path such as docs/...", target),
					})
				}
			}
		}
	}
	return issues
}

func unreleasedTargetResolves(target string, repo fs.FS) bool {
	file, _, _ := strings.Cut(target, "#")
	if file == "" || urlSchemeRe.MatchString(file) {
		return true
	}
	file = path.Clean(strings.TrimPrefix(file, "/"))
	if !fs.ValidPath(file) {
		return false
	}
	_, err := fs.Stat(repo, file)
	return err == nil
}

func anchorInHeadings(anchor string, headings []string) bool {
	for _, h := range headings {
		if docs.MigrationAnchor(h) == anchor {
			return true
		}
	}
	return false
}

func readDocHeadings(repo fs.FS, path string) ([]string, bool) {
	if repo == nil {
		return nil, false
	}
	body, err := fs.ReadFile(repo, path)
	if err != nil {
		return nil, false
	}
	return markdownHeadings(string(body)), true
}

func mergeIssues(sets ...[]ChangelogIssue) []ChangelogIssue {
	var all []ChangelogIssue
	for _, set := range sets {
		all = append(all, set...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Line < all[j].Line })
	return all
}
