package jobs

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	docs "github.com/sparkwing-dev/sparkwing/pkg/docs"
)

type ChangelogIssue struct {
	Line     int
	Category string
	Message  string
}

func (i ChangelogIssue) Format() string {
	return fmt.Sprintf("CHANGELOG.md:%d: %s: %s", i.Line, i.Category, i.Message)
}

func LintChangelog(body string, migrations fs.FS) []ChangelogIssue {
	var issues []ChangelogIssue
	sections := docs.ParseChangelog(body)
	for _, s := range sections {
		issues = append(issues, lintSectionHeadingsDedupe(s)...)
		issues = append(issues, lintSectionBreakingEntries(s, migrations, strings.EqualFold(s.Version, "Unreleased"))...)
	}
	sortIssues(issues)
	return issues
}

func CheckChangelogLint(ctx context.Context, repoRoot string) error {
	body, err := readChangelog(repoRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read CHANGELOG.md: %w", err)
	}
	issues := mergeIssues(
		LintChangelog(string(body), migrationsFS(repoRoot)),
		LintChangelogDocLinks(string(body), os.DirFS(repoRoot)),
		LintUnreleasedRelativeLinks(string(body), os.DirFS(repoRoot)),
	)
	if len(issues) == 0 {
		return nil
	}
	var b strings.Builder
	for _, i := range issues {
		b.WriteString(i.Format())
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "%d issue(s)\n", len(issues))
	return fmt.Errorf("%s", b.String())
}

const schemaBreakCategory = "unmarked-schema-break"

// LintSchemaBreak checks that a runs-store schema change is described in the
// changelog section being cut. A listed older store upgrades in place, one step
// at a time, and an older binary then refuses it, so every change needs a
// `(Breaking)` entry naming the schema.
func LintSchemaBreak(body, version string, prevSchema, curSchema int) []ChangelogIssue {
	if prevSchema == curSchema {
		return nil
	}
	sections := docs.ParseChangelog(body)
	var versionSec, unreleasedSec *docs.ReleaseSection
	for i := range sections {
		switch {
		case strings.EqualFold(sections[i].Version, version):
			versionSec = &sections[i]
		case strings.EqualFold(sections[i].Version, "Unreleased"):
			unreleasedSec = &sections[i]
		}
	}
	for _, s := range []*docs.ReleaseSection{versionSec, unreleasedSec} {
		if s != nil && sectionHasSchemaBreakEntry(*s) {
			return nil
		}
	}
	line := 1
	label := version
	switch {
	case versionSec != nil:
		line = versionSec.StartLine
		label = versionSec.Version
	case unreleasedSec != nil:
		line = unreleasedSec.StartLine
		label = unreleasedSec.Version
	}
	return []ChangelogIssue{{
		Line:     line,
		Category: schemaBreakCategory,
		Message: fmt.Sprintf(
			"runs-store schema changed %d -> %d, so this release upgrades stores in place through the steps in schemaUpgrades and older binaries refuse them afterward, but [%s] has no `(Breaking)` entry naming the schema; mark the change `(Breaking)`",
			prevSchema, curSchema, label,
		),
	}}
}

const (
	wireBreakCategory     = "unmarked-wire-break"
	wireMigrationCategory = "missing-wire-migration"
	wireCoverageCategory  = "undeclared-wire-cut"
)

// safety: the scope narrows the search for a declaration; the identifier check
// is what proves the entry covers this cut, so the list can hold every scope a
// wire cut has actually shipped under without reopening that hole.
var wireScopes = []string{"wingd", "wingwire", "wire", "api", "controller", "cache"}

var wireScopeRe = regexp.MustCompile(`(?i)\b(wingd|wingwire|wire|api|controller|cache)\b`)

// safety: a declared identifier stands for itself and the entries beneath it,
// never for a sibling that merely shares its spelling as a prefix, so "hello"
// does not declare "hello_ack" and a named field does not declare its type.
func declaresIdentifier(text, identifier string) bool {
	if identifier == "" {
		return false
	}
	for at := 0; at+len(identifier) <= len(text); {
		found := strings.Index(text[at:], identifier)
		if found < 0 {
			return false
		}
		start := at + found
		end := start + len(identifier)
		if (start == 0 || !identifierByte(text[start-1])) && boundaryAfter(text, end) && !methodQualified(text, start, identifier) {
			return true
		}
		at = start + 1
	}
	return false
}

// safety: "GET /api/v1/runs" names one operation, not the path, so an
// occurrence a method qualifies does not declare the bare route and its other
// methods with it.
func methodQualified(text string, start int, identifier string) bool {
	if !strings.HasPrefix(identifier, "/") || start == 0 || text[start-1] != ' ' {
		return false
	}
	word := start - 1
	for word > 0 && text[word-1] >= 'A' && text[word-1] <= 'Z' {
		word--
	}
	return specMethods[strings.ToLower(text[word:start-1])]
}

// safety: a separator only continues an identifier when something follows it,
// so a sentence ending "drops stats_reset." still declares stats_reset while
// "grant.lease_token" still does not declare grant.
func boundaryAfter(text string, end int) bool {
	if end == len(text) {
		return true
	}
	if strings.IndexByte("./-:", text[end]) >= 0 {
		return end+1 == len(text) || !identifierByte(text[end+1])
	}
	return !identifierByte(text[end])
}

func identifierByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	return strings.IndexByte("_./-:{}", b) >= 0
}

func cutDeclared(text string, c wireCut) bool {
	for _, identifier := range c.covering() {
		if declaresIdentifier(text, identifier) {
			return true
		}
	}
	return false
}

// LintWireBreak checks that every cut in the daemon's wire surface is declared
// in the changelog section being cut. A cut needs a `(Breaking)` entry under a
// wire scope, a migration section its link resolves to, and its identifier
// spelled verbatim in one of the two, because a pinned pipeline binary meets
// the cut at run time and its operator has only the release notes to go on.
func LintWireBreak(body, version string, cuts []wireCut, migrations fs.FS) []ChangelogIssue {
	if len(cuts) == 0 {
		return nil
	}
	section := changelogSectionFor(body, version)
	if section == nil {
		return []ChangelogIssue{{
			Line:     1,
			Category: wireBreakCategory,
			Message: fmt.Sprintf("%s, but the changelog has no [%s] or [Unreleased] section to declare it in",
				describeWireCuts(cuts), version),
		}}
	}
	isUnreleased := strings.EqualFold(section.Version, "Unreleased")
	var declarations []docs.ReleaseEntry
	for _, e := range section.Entries {
		if scope := breakingScopeRe.FindStringSubmatch(e.Body); scope != nil && wireScopeRe.MatchString(scope[1]) {
			declarations = append(declarations, e)
		}
	}
	if len(declarations) == 0 {
		return []ChangelogIssue{{
			Line:     section.StartLine,
			Category: wireBreakCategory,
			Message: fmt.Sprintf("%s, but [%s] has no `(Breaking)` entry under a wire scope (%s); mark the cut and link a section in docs/migrations/%s",
				describeWireCuts(cuts), section.Version, strings.Join(wireScopes, ", "), expectedMigrationPath(section.Version, isUnreleased)),
		}}
	}
	// safety: only an entry that names a cut is treated as the declaration, so a
	// breaking entry about something else under the same scope is neither the
	// answer nor asked to carry a wire migration link it has no use for.
	declaring := declaringEntries(*section, declarations, cuts, migrations, isUnreleased)
	if len(declaring) == 0 {
		return []ChangelogIssue{{
			Line:     section.StartLine,
			Category: wireCoverageCategory,
			Message: fmt.Sprintf("%s, and no `(Breaking)` entry in [%s] names any of it; name each cut in the entry or in the migration section it links, or name the route, operation, or message type it sits under",
				describeWireCuts(cuts), section.Version),
		}}
	}
	declared := ""
	var issues []ChangelogIssue
	for _, e := range declaring {
		links := migrationLinkRe.FindAllStringSubmatch(e.Body, -1)
		if len(links) == 0 {
			issues = append(issues, ChangelogIssue{
				Line:     e.TitleLine,
				Category: wireMigrationCategory,
				Message: fmt.Sprintf("`(Breaking)` entry in [%s] links no migration section; link docs/migrations/%s",
					section.Version, expectedMigrationPath(section.Version, isUnreleased)),
			})
			continue
		}
		sections, linkIssues := migrationSections(*section, e, links, migrations, isUnreleased)
		issues = append(issues, linkIssues...)
		if len(linkIssues) > 0 {
			continue
		}
		declared += e.Body + "\n" + strings.Join(sections, "\n") + "\n"
	}
	if declared == "" {
		return issues
	}
	var missing []string
	for _, c := range cuts {
		if !cutDeclared(declared, c) {
			missing = append(missing, c.describe())
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return append(issues, ChangelogIssue{
		Line:     declaring[0].TitleLine,
		Category: wireCoverageCategory,
		Message: fmt.Sprintf("the `(Breaking)` entry in [%s] and its migration section do not name %d of %d cut(s): %s; name each one verbatim in the entry or the section it links, or name the route, operation, or message type it sits under",
			section.Version, len(missing), len(cuts), strings.Join(missing, "; ")),
	})
}

func declaringEntries(section docs.ReleaseSection, candidates []docs.ReleaseEntry, cuts []wireCut, migrations fs.FS, isUnreleased bool) []docs.ReleaseEntry {
	var declaring []docs.ReleaseEntry
	for _, e := range candidates {
		text := e.Body
		links := migrationLinkRe.FindAllStringSubmatch(e.Body, -1)
		if len(links) > 0 {
			sections, _ := migrationSections(section, e, links, migrations, isUnreleased)
			text += "\n" + strings.Join(sections, "\n")
		}
		for _, c := range cuts {
			if cutDeclared(text, c) {
				declaring = append(declaring, e)
				break
			}
		}
	}
	return declaring
}

func migrationSections(s docs.ReleaseSection, e docs.ReleaseEntry, links [][]string, migrations fs.FS, isUnreleased bool) (bodies []string, issues []ChangelogIssue) {
	for _, link := range links {
		path, anchor, _ := strings.Cut(link[1], "#")
		path, anchor = strings.TrimSpace(path), strings.TrimSpace(anchor)
		if want := expectedMigrationPath(s.Version, isUnreleased); path != want {
			issues = append(issues, ChangelogIssue{
				Line:     e.TitleLine,
				Category: "version-mismatch",
				Message:  fmt.Sprintf("(Breaking) entry in [%s] links to docs/migrations/%s but should link to docs/migrations/%s", s.Version, path, want),
			})
			continue
		}
		headings, exists := readMigrationHeadings(migrations, path)
		if !exists {
			issues = append(issues, ChangelogIssue{
				Line:     e.TitleLine,
				Category: "missing-migration-file",
				Message:  fmt.Sprintf("(Breaking) entry links to docs/migrations/%s but the file does not exist", path),
			})
			continue
		}
		body, found := migrationSectionBody(migrations, path, anchor)
		if !found {
			issues = append(issues, ChangelogIssue{
				Line:     e.TitleLine,
				Category: "missing-migration-anchor",
				Message: fmt.Sprintf("(Breaking) entry links to docs/migrations/%s#%s but that anchor matches no H2 in the file; available headings: %s",
					path, anchor, formatAnchorList(headings)),
			})
			continue
		}
		bodies = append(bodies, body)
	}
	return bodies, issues
}

func migrationSectionBody(migrations fs.FS, path, anchor string) (body string, found bool) {
	if anchor == "" || migrations == nil {
		return "", false
	}
	data, err := readMigrationContent(migrations, path)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "## ") {
			if found {
				break
			}
			found = docs.MigrationAnchor(strings.TrimSpace(strings.TrimPrefix(line, "## "))) == anchor
			continue
		}
		if found {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String(), found
}

func expectedMigrationPath(version string, isUnreleased bool) string {
	if isUnreleased {
		return "_unreleased.md"
	}
	if !strings.HasPrefix(version, "v") {
		version = "v" + version
	}
	return version + ".md"
}

func changelogSectionFor(body, version string) *docs.ReleaseSection {
	sections := docs.ParseChangelog(body)
	var versionSec, unreleasedSec *docs.ReleaseSection
	for i := range sections {
		switch {
		case strings.EqualFold(sections[i].Version, version):
			versionSec = &sections[i]
		case strings.EqualFold(sections[i].Version, "Unreleased"):
			unreleasedSec = &sections[i]
		}
	}
	if versionSec != nil {
		return versionSec
	}
	return unreleasedSec
}

func describeWireCuts(cuts []wireCut) string {
	described := describeCuts(cuts)
	if len(described) == 1 {
		return "the daemon's wire surface cuts " + described[0]
	}
	if len(described) > 6 {
		return fmt.Sprintf("the daemon's wire surface cuts %d entries (%s, and %d more)",
			len(described), strings.Join(described[:6], "; "), len(described)-6)
	}
	return fmt.Sprintf("the daemon's wire surface cuts %d entries (%s)", len(described), strings.Join(described, "; "))
}

func sectionHasSchemaBreakEntry(s docs.ReleaseSection) bool {
	for _, e := range s.Entries {
		if breakingScopeRe.MatchString(e.Body) && strings.Contains(strings.ToLower(e.Body), "schema") {
			return true
		}
	}
	return false
}

var (
	breakingScopeRe = regexp.MustCompile(`(?m)^-\s+\*\*([^*]+?)\s*\(Breaking\)\s*:\*\*`)
	migrationLinkRe = regexp.MustCompile(`\(docs/migrations/([^)]+)\)`)
	sdkScopeRe      = regexp.MustCompile(`(?i)(^|[\s+])(sdk|typescript)([\s+]|$)`)
)

func lintSectionHeadingsDedupe(s docs.ReleaseSection) []ChangelogIssue {
	var issues []ChangelogIssue
	firstSeen := map[string]int{}
	for _, h := range s.Headings {
		key := normalizeHeadingName(h.Name)
		if prev, ok := firstSeen[key]; ok {
			fix := "move its bullets under the first heading and delete the repeat"
			if s.Version == "Unreleased" {
				fix = "move unreleased entries to docs/changes/<slug>.md and run bash bin/sync-docs.sh"
			}
			issues = append(issues, ChangelogIssue{
				Line:     h.Line,
				Category: "duplicate-heading",
				Message: fmt.Sprintf("### %s appears more than once in [%s] (first at line %d); %s",
					h.Name, s.Version, prev, fix),
			})
			continue
		}
		firstSeen[key] = h.Line
	}
	return issues
}

func normalizeHeadingName(s string) string { return s }

// safety: requireSDKGuide holds the unreleased section and the section being cut to
// VERSIONING.md's SDK promise; released sections keep the guides they shipped with.
func lintSectionBreakingEntries(s docs.ReleaseSection, migrations fs.FS, requireSDKGuide bool) []ChangelogIssue {
	var issues []ChangelogIssue
	isUnreleased := strings.EqualFold(s.Version, "Unreleased")
	for _, e := range s.Entries {
		scope := breakingScopeRe.FindStringSubmatch(e.Body)
		if scope == nil {
			continue
		}
		links := migrationLinkRe.FindAllStringSubmatch(e.Body, -1)
		// safety: until paid launch a non-SDK (Breaking) entry may link no guide here; the wire and
		// schema checks require theirs separately, and any link an entry carries must resolve.
		if len(links) == 0 && requireSDKGuide && sdkScopeRe.MatchString(scope[1]) {
			issues = append(issues, ChangelogIssue{
				Line:     e.TitleLine,
				Category: "missing-migration-link",
				Message: fmt.Sprintf("SDK (Breaking) entry in [%s] links no migration section; VERSIONING.md promises a guide for every SDK break, so write one in docs/migrations/%s and link its #anchor",
					s.Version, unreleasedGuideName),
			})
		}
		for _, m := range links {
			issues = append(issues, validateMigrationLink(s, e, m[1], migrations, isUnreleased)...)
		}
	}
	return issues
}

func validateMigrationLink(s docs.ReleaseSection, e docs.ReleaseEntry, urlTail string, migrations fs.FS, isUnreleased bool) []ChangelogIssue {
	path, anchor, _ := strings.Cut(urlTail, "#")
	path = strings.TrimSpace(path)
	anchor = strings.TrimSpace(anchor)

	if !isUnreleased {
		expected := s.Version
		if !strings.HasPrefix(expected, "v") {
			expected = "v" + expected
		}
		expectedPath := expected + ".md"
		if path != expectedPath {
			return []ChangelogIssue{{
				Line:     e.TitleLine,
				Category: "version-mismatch",
				Message: fmt.Sprintf("(Breaking) entry in [%s] links to docs/migrations/%s but should link to docs/migrations/%s",
					s.Version, path, expectedPath),
			}}
		}
	}

	headings, fileExists := readMigrationHeadings(migrations, path)
	if !fileExists {
		return []ChangelogIssue{{
			Line:     e.TitleLine,
			Category: "missing-migration-file",
			Message: fmt.Sprintf("(Breaking) entry links to docs/migrations/%s but the file does not exist (create it with the H2 sections the entry references)",
				path),
		}}
	}

	if anchor == "" {
		return []ChangelogIssue{{
			Line:     e.TitleLine,
			Category: "missing-migration-anchor",
			Message: fmt.Sprintf("(Breaking) entry links to docs/migrations/%s but the link has no #anchor; available headings: %s",
				path, formatAnchorList(headings)),
		}}
	}
	for _, h := range headings {
		if docs.MigrationAnchor(h) == anchor {
			return nil
		}
	}
	return []ChangelogIssue{{
		Line:     e.TitleLine,
		Category: "missing-migration-anchor",
		Message: fmt.Sprintf("(Breaking) entry links to docs/migrations/%s#%s but that anchor matches no heading in the file; available headings: %s",
			path, anchor, formatAnchorList(headings)),
	}}
}

func readMigrationHeadings(migrations fs.FS, path string) ([]string, bool) {
	if migrations == nil {
		return nil, false
	}
	body, err := readMigrationContent(migrations, path)
	if err != nil {
		return nil, false
	}
	return markdownHeadings(string(body)), true
}

// safety: an anchor resolves off any heading level, so restricting this to H2
// would report a link that works as broken.
func markdownHeadings(body string) []string {
	var headings []string
	for line := range strings.Lines(body) {
		if m := headingRe.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil {
			headings = append(headings, strings.TrimSpace(m[1]))
		}
	}
	return headings
}

func formatAnchorList(headings []string) string {
	if len(headings) == 0 {
		return "(file has no H2 headings yet)"
	}
	anchors := make([]string, 0, len(headings))
	for _, h := range headings {
		anchors = append(anchors, "#"+docs.MigrationAnchor(h))
	}
	return strings.Join(anchors, ", ")
}

func sortIssues(issues []ChangelogIssue) {
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Line != issues[j].Line {
			return issues[i].Line < issues[j].Line
		}
		return issues[i].Category < issues[j].Category
	})
}

func migrationsFS(repoRoot string) fs.FS {
	dir := filepath.Join(repoRoot, "docs", "migrations")
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return os.DirFS(dir)
	}
	return emptyFS{}
}

type emptyFS struct{}

func (emptyFS) Open(string) (fs.File, error) { return nil, fs.ErrNotExist }

func readMigrationContent(migrations fs.FS, path string) ([]byte, error) {
	if path == "_unreleased.md" {
		return docs.CollectMigration(migrations)
	}
	return fs.ReadFile(migrations, path)
}
