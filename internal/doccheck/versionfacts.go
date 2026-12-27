package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

var versionFacts = []struct {
	doc      string
	docRE    *regexp.Regexp
	source   string
	sourceRE *regexp.Regexp
}{
	{
		"docs/known-limitations.md", regexp.MustCompile(`Cloud runners have Go (\d+\.\d+)`),
		"build/Dockerfile.runner", regexp.MustCompile(`(?m)^FROM golang:(\d+\.\d+)\S* AS tools$`),
	},
	{
		"docs/known-limitations.md", regexp.MustCompile(`Cloud runners have [^\n]*Node (\d+)`),
		"build/Dockerfile.runner", regexp.MustCompile(`(?m)^COPY --from=node:(\d+)`),
	},
	{
		"VERSIONING.md", regexp.MustCompile(`OpenAPI (\d+\.\d+)`),
		"api/openapi.yaml", regexp.MustCompile(`(?m)^openapi: (\d+\.\d+)`),
	},
	{
		"README.md", regexp.MustCompile(`OpenAPI (\d+\.\d+)`),
		"api/openapi.yaml", regexp.MustCompile(`(?m)^openapi: (\d+\.\d+)`),
	},
}

func checkVersionFacts(repoRoot string) bool {
	version := func(file string, re *regexp.Regexp) (string, error) {
		// #nosec G703 -- a build-time tool reading paths the operator names
		data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(file)))
		if err != nil {
			return "", err
		}
		m := re.FindSubmatch(data)
		if m == nil {
			return "", fmt.Errorf("%s has no match for %s; update the pattern in internal/doccheck/versionfacts.go", file, re)
		}
		return string(m[1]), nil
	}
	var problems []string
	for _, fact := range versionFacts {
		documented, err := version(fact.doc, fact.docRE)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		shipped, err := version(fact.source, fact.sourceRE)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if documented != shipped {
			problems = append(problems, fmt.Sprintf("%s says %s where %s has %s", fact.doc, documented, fact.source, shipped))
		}
	}
	fmt.Printf("doccheck/version-facts: %d documented version(s) -- %d problem(s)\n", len(versionFacts), len(problems))
	for _, p := range problems {
		fmt.Fprintln(os.Stdout, "  "+p)
	}
	return len(problems) == 0
}
