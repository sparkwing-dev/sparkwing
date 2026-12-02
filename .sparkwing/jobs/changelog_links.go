package jobs

import (
	"bufio"
	"fmt"
	"io/fs"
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
// docs/migrations/_unreleased.md links, so a ../ or ./ target in an unreleased entry resolves nowhere.
var relativeLinkRe = regexp.MustCompile(`\]\((\.\.?/[^)\s]*)\)`)

var releaseHeadingRe = regexp.MustCompile(`^##\s`)

// LintUnreleasedRelativeLinks reports every link in the Unreleased section, where collected fragments land, whose
// target starts with ../ or ./.
func LintUnreleasedRelativeLinks(body string) []ChangelogIssue {
	var issues []ChangelogIssue
	unreleased := false
	for line, text := range strings.Split(body, "\n") {
		if releaseHeadingRe.MatchString(text) {
			unreleased = strings.Contains(strings.ToLower(text), "unreleased")
			continue
		}
		if !unreleased {
			continue
		}
		for _, m := range relativeLinkRe.FindAllStringSubmatch(text, -1) {
			issues = append(issues, ChangelogIssue{
				Line:     line + 1,
				Category: relativeUnreleasedLinkCategory,
				Message:  fmt.Sprintf("links to %s; the release copies this entry into CHANGELOG.md, so use a docs/... path", m[1]),
			})
		}
	}
	return issues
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
