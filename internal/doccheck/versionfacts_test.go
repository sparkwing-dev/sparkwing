package main

import (
	"path/filepath"
	"testing"
)

func TestRepositoryDocsNameTheShippedVersions(t *testing.T) {
	if !checkVersionFacts(filepath.Join("..", "..")) {
		t.Fatal("a documented version disagrees with the file that sets it")
	}
}

func TestVersionFactsFailOnAStaleDocument(t *testing.T) {
	for _, tc := range []struct {
		name, golang, node, versioning, readme string
		ok                                     bool
	}{
		{"current", "1.31", "26", "OpenAPI 4.2", "OpenAPI 4.2", true},
		{"stale go", "1.30", "26", "OpenAPI 4.2", "OpenAPI 4.2", false},
		{"stale node", "1.31", "24", "OpenAPI 4.2", "OpenAPI 4.2", false},
		{"stale openapi", "1.31", "26", "OpenAPI 4.1", "OpenAPI 4.2", false},
		{"statement gone", "1.31", "26", "OpenAPI 4.2", "", false},
	} {
		root := t.TempDir()
		writeRepoFile(t, root, "build/Dockerfile.runner", "FROM golang:1.31.4-bookworm@sha256:ab AS tools\nCOPY --from=node:26.2.0-bookworm-slim /node /node\n")
		writeRepoFile(t, root, "api/openapi.yaml", "openapi: 4.2.0\n")
		writeRepoFile(t, root, "docs/known-limitations.md", "Cloud runners have Go "+tc.golang+", Node "+tc.node+", Docker and Git.\n")
		writeRepoFile(t, root, "VERSIONING.md", tc.versioning+"\n")
		writeRepoFile(t, root, "README.md", tc.readme+"\n")
		if got := checkVersionFacts(root); got != tc.ok {
			t.Errorf("%s: passed=%v, want %v", tc.name, got, tc.ok)
		}
	}
}
