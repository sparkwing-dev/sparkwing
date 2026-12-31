package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sparkwing-dev/sparkwing/pkg/docs"
)

var mdLinkRE = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]+)\)`)

var (
	fenceRE      = regexp.MustCompile("^\\s*(`{3,}|~{3,})([^`]*)$")
	headingRE    = regexp.MustCompile(`^#{1,6}\s+(.+?)(?:\s+#+)?\s*$`)
	htmlAnchorRE = regexp.MustCompile(`<a\s[^>]*?\b(?:id|name)="([^"]+)"`)
)

func proseLines(body string) []string {
	lines := strings.Split(body, "\n")
	fence := ""
	for i, line := range lines {
		m := fenceRE.FindStringSubmatch(line)
		switch {
		case fence == "" && m == nil:
			continue
		case fence == "":
			fence = m[1]
		case m != nil && strings.HasPrefix(m[1], fence) && strings.TrimSpace(m[2]) == "":
			fence = ""
		}
		lines[i] = ""
	}
	return lines
}

func pageAnchors(body string) map[string]bool {
	anchors := map[string]bool{}
	seen := map[string]int{}
	for _, line := range proseLines(body) {
		for _, m := range htmlAnchorRE.FindAllStringSubmatch(line, -1) {
			anchors[m[1]] = true
		}
		m := headingRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		slug := docs.MigrationAnchor(mdLinkRE.ReplaceAllString(m[1], "$1"))
		seen[slug]++
		if n := seen[slug]; n > 1 {
			slug = fmt.Sprintf("%s-%d", slug, n-1)
		}
		anchors[slug] = true
	}
	return anchors
}

func deadAnchors(rel, linkDir, body string) []string {
	var dead []string
	for ln, line := range proseLines(body) {
		for _, m := range mdLinkRE.FindAllStringSubmatch(line, -1) {
			file, anchor, _ := strings.Cut(m[2], "#")
			if anchor == "" || !strings.HasSuffix(file, ".md") || strings.Contains(file, "://") {
				continue
			}
			// #nosec G703 -- a build-time tool reading paths the operator names
			target, err := os.ReadFile(filepath.Join(linkDir, file))
			if err != nil {
				// safety: the callers report a link to a missing file themselves.
				continue
			}
			if !pageAnchors(string(target))[anchor] {
				dead = append(dead, fmt.Sprintf("%s:%d: %q -> no heading in %s has the anchor #%s", rel, ln+1, m[2], file, anchor))
			}
		}
	}
	return dead
}

func checkLinks(contentDir string) bool {
	var broken []string
	var checked int
	// #nosec G703 -- a build-time tool reading paths the operator names
	_ = filepath.Walk(contentDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".md") {
			return err
		}
		// #nosec G122 -- a TOCTOU swap here needs write access to the checkout this build-time check already trusts
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		rel, _ := filepath.Rel(contentDir, path)
		linkDir := filepath.Dir(path)
		if filepath.Dir(rel) == "changes" {
			// hack: fragments are collected into the repository-root CHANGELOG.md, which owns their relative links.
			linkDir = filepath.Dir(contentDir)
		}
		for ln, line := range strings.Split(string(data), "\n") {
			for _, m := range mdLinkRE.FindAllStringSubmatch(line, -1) {
				target := m[2]
				if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
					strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "#") {
					continue
				}
				file := target
				if i := strings.IndexByte(file, '#'); i >= 0 {
					file = file[:i]
				}
				if file == "" || !strings.HasSuffix(file, ".md") {
					continue
				}
				checked++
				resolved := filepath.Join(linkDir, file)
				// #nosec G703 -- a build-time tool reading paths the operator names
				if _, statErr := os.Stat(resolved); statErr != nil {
					broken = append(broken, fmt.Sprintf("%s:%d: %q -> missing %s", rel, ln+1, target, file))
				}
			}
		}
		// safety: a fragment's anchor names a section that exists only once the release collects the fragments.
		if dir := filepath.ToSlash(filepath.Dir(rel)); dir != "changes" && dir != "migrations/unreleased" {
			broken = append(broken, deadAnchors(rel, linkDir, string(data))...)
		}
		return nil
	})

	fmt.Printf("doccheck/links: %d intra-doc .md link(s) -- %d broken or naming no heading\n", checked, len(broken))
	if len(broken) > 0 {
		fmt.Printf("\n%d broken doc link(s) (renamed/deleted target or heading):\n", len(broken))
		for _, b := range broken {
			fmt.Println("  " + b)
		}
		return false
	}
	fmt.Println("\nNO BROKEN DOC LINKS")
	return true
}
