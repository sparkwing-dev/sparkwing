package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var auxDocGlobs = []string{
	"*.md",
	"charts/*/README.md",
	"install/*/*/README.md",
	"web/*.md",
}

func auxDocFiles(repoRoot string) []string {
	seen := map[string]bool{}
	var out []string
	for _, g := range auxDocGlobs {
		matches, _ := filepath.Glob(filepath.Join(repoRoot, g))
		for _, m := range matches {
			if filepath.Base(m) == "CHANGELOG.md" {
				continue
			}
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	sort.Strings(out)
	return out
}

var pipelineFlagTagRE = regexp.MustCompile(`flag:"([a-z0-9][a-z0-9-]*)"`)

// safety: pipeline arguments follow --, so a pipeline owns every flag name and
// a flag it declares is live however a banned pattern reads.
func pipelineOwnedFlags(files []string) map[string]bool {
	owned := map[string]bool{}
	for _, path := range files {
		// #nosec G703 -- a build-time tool reading paths the operator names
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, m := range pipelineFlagTagRE.FindAllStringSubmatch(string(data), -1) {
			owned[m[1]] = true
		}
	}
	return owned
}

var matchedFlagRE = regexp.MustCompile(`--([a-z0-9][a-z0-9-]*)`)

// safety: a banned pattern ends at the flag it bans, so the last flag in the
// match is the one the rule is judging.
func ownsMatchedFlag(owned map[string]bool, match string) bool {
	found := matchedFlagRE.FindAllStringSubmatch(match, -1)
	if len(found) == 0 {
		return false
	}
	return owned[found[len(found)-1][1]]
}

func checkAuxDocs(repoRoot string) bool {
	valid, posArgs := loadRegistry()

	mdFiles := auxDocFiles(repoRoot)
	goFiles, _ := filepath.Glob(filepath.Join(repoRoot, ".sparkwing", "*.go"))
	jobFiles, _ := filepath.Glob(filepath.Join(repoRoot, ".sparkwing", "jobs", "*.go"))
	yamlFiles, _ := filepath.Glob(filepath.Join(repoRoot, "examples", "*.yaml"))
	nonMD := append(append(append([]string{}, goFiles...), jobFiles...), yamlFiles...)
	ownedFlags := pipelineOwnedFlags(append(append([]string{}, goFiles...), jobFiles...))

	var hits []string
	var verbs, links int

	for _, path := range mdFiles {
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "aux-docs: read error:", rerr)
			return false
		}
		doc := string(data)
		rel, _ := filepath.Rel(repoRoot, path)

		for ln, line := range strings.Split(doc, "\n") {
			for _, b := range banned {
				if m := b.re.FindString(line); m != "" && !ownsMatchedFlag(ownedFlags, m) {
					hits = append(hits, fmt.Sprintf("%s:%d: dead token %q -- %s", rel, ln+1, m, b.want))
				}
			}
			for _, lm := range mdLinkRE.FindAllStringSubmatch(line, -1) {
				target := lm[2]
				if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
					strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "#") {
					continue
				}
				if i := strings.IndexByte(target, '#'); i >= 0 {
					target = target[:i]
				}
				if target == "" || !strings.HasSuffix(target, ".md") {
					continue
				}
				links++
				// #nosec G703 -- a build-time tool reading paths the operator names
				if _, statErr := os.Stat(filepath.Join(filepath.Dir(path), target)); statErr != nil {
					hits = append(hits, fmt.Sprintf("%s:%d: broken link -> missing %s", rel, ln+1, target))
				}
			}
		}

		hits = append(hits, deadAnchors(rel, filepath.Dir(path), doc)...)

		for _, inv := range extractInvocations(rel, normalizeUnprefixedInvocations(doc)) {
			verbs++
			if problem := judgeInvocation(inv, valid, posArgs); problem != "" {
				hits = append(hits, problem)
			}
		}
	}

	for _, path := range nonMD {
		// #nosec G703 -- a build-time tool reading paths the operator names
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "aux-docs: read error:", rerr)
			return false
		}
		rel, _ := filepath.Rel(repoRoot, path)
		for ln, line := range strings.Split(string(data), "\n") {
			for _, b := range banned {
				if m := b.re.FindString(line); m != "" && !ownsMatchedFlag(ownedFlags, m) {
					hits = append(hits, fmt.Sprintf("%s:%d: dead token %q -- %s", rel, ln+1, m, b.want))
				}
			}
			var candidates []string
			if strings.Contains(line, "Command:") {
				for _, m := range quotedCmdRE.FindAllStringSubmatch(line, -1) {
					candidates = append(candidates, m[1])
				}
			}
			for _, m := range inlineCodeRE.FindAllStringSubmatch(line, -1) {
				candidates = append(candidates, m[1])
			}
			for _, m := range goRunCmdRE.FindAllStringSubmatch(line, -1) {
				candidates = append(candidates, m[1])
			}
			if strings.HasSuffix(path, ".yaml") {
				if m := yamlRunCmdRE.FindStringSubmatch(line); m != nil {
					candidates = append(candidates, m[1])
				}
			}
			for _, c := range candidates {
				inv, ok := parseInvocation(rel, ln+1, c)
				if !ok {
					continue
				}
				verbs++
				if unknown := resolvePath(inv.binary, inv.tokens, valid, posArgs); unknown != "" {
					hits = append(hits, fmt.Sprintf("%s:%d: `%s` -- no such command %q", inv.file, inv.line, inv.raw, unknown))
				} else if err := fragmentFlagError(inv.binary, c, false); err != nil {
					hits = append(hits, fmt.Sprintf("%s:%d: `%s` -- %v", inv.file, inv.line, inv.raw, err))
				}
			}
		}
	}

	fmt.Printf("doccheck/aux-docs: %d markdown + %d pipeline/example file(s), %d invocation(s), %d link(s) -- %d hit(s)\n",
		len(mdFiles), len(nonMD), verbs, links, len(hits))
	if len(hits) > 0 {
		fmt.Printf("\n%d aux-doc problem(s):\n", len(hits))
		for _, h := range hits {
			fmt.Printf("  %s\n", h)
		}
		return false
	}
	fmt.Printf("\nNO DRIFT IN AUX DOCS, PIPELINE HELP, OR EXAMPLES\n")
	return true
}

var (
	quotedCmdRE = regexp.MustCompile(`"(sparkwing [^"]*)"`)

	goRunCmdRE = regexp.MustCompile("go run \\./cmd/(sparkwing(?:-runner)? [^\"`]*)")

	yamlRunCmdRE = regexp.MustCompile(`run:\s*(sparkwing\s.*)$`)
)

type sidebar struct {
	Categories []struct {
		Label string   `json:"label"`
		Slugs []string `json:"slugs"`
	} `json:"categories"`
	Excluded []string `json:"excluded"`
}

func checkSidebar(contentDir string) bool {
	// #nosec G703 -- a build-time tool reading paths the operator names
	data, err := os.ReadFile(filepath.Join(contentDir, "_sidebar.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "sidebar: read:", err)
		return false
	}
	var sb sidebar
	if err := json.Unmarshal(data, &sb); err != nil {
		fmt.Fprintln(os.Stderr, "sidebar: parse:", err)
		return false
	}

	listed := map[string]bool{}
	var problems []string
	for _, c := range sb.Categories {
		for _, s := range c.Slugs {
			listed[s] = true
			// #nosec G703 -- a build-time tool reading paths the operator names
			if _, statErr := os.Stat(filepath.Join(contentDir, s+".md")); statErr != nil {
				problems = append(problems, fmt.Sprintf("category %q lists %q but docs/%s.md does not exist", c.Label, s, s))
			}
		}
	}

	excluded := func(slug string) bool {
		for _, e := range sb.Excluded {
			if slug == e || (strings.HasSuffix(e, "/") && strings.HasPrefix(slug, e)) {
				return true
			}
		}
		return false
	}

	for _, e := range sb.Excluded {
		target := filepath.Join(contentDir, strings.TrimSuffix(e, "/"))
		if !strings.HasSuffix(e, "/") {
			target += ".md"
		}
		// #nosec G703 -- a build-time tool reading paths the operator names
		if _, statErr := os.Stat(target); statErr != nil {
			problems = append(problems, fmt.Sprintf("excluded entry %q names nothing in docs/ -- stale exclusion", e))
		}
	}

	entries, err := os.ReadDir(contentDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sidebar: readdir:", err)
		return false
	}
	var pages int
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || e.Name() == "README.md" {
			continue
		}
		pages++
		slug := strings.TrimSuffix(e.Name(), ".md")
		if !listed[slug] && !excluded(slug) {
			problems = append(problems, fmt.Sprintf("docs/%s.md is neither in a sidebar category nor in \"excluded\" -- unreachable from navigation", slug))
		}
	}

	fmt.Printf("doccheck/sidebar: %d page(s) vs %d listed slug(s) -- %d problem(s)\n", pages, len(listed), len(problems))
	if len(problems) > 0 {
		fmt.Printf("\n%d sidebar problem(s):\n", len(problems))
		for _, p := range problems {
			fmt.Printf("  %s\n", p)
		}
		return false
	}
	fmt.Printf("\nSIDEBAR AND DOCS TREE AGREE\n")
	return true
}
