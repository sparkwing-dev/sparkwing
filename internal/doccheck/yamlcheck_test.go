package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryYAMLExamplesLoadAndSuitAutomation(t *testing.T) {
	if !checkYAMLConfigs(filepath.Join("..", "..", "docs")) {
		t.Fatal("a sparkwing.yaml example in docs fails to load or repository automation skips it")
	}
}

func TestYAMLExamplesUseProjectSchema(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"final", "defaults: {guards: {when: [where:local]}}\npipelines:\n- name: build\n  entrypoint: Build\n  on: {schedule: [{cron: '@daily', where: local}]}\n", true},
		{"connections", "profiles: {}\npipelines:\n- name: build\n  entrypoint: Build\n", false},
		{"mapping_schedule", "pipelines:\n- name: build\n  entrypoint: Build\n  on: {schedule: {cron: '@daily', where: local}}\n", false},
		{"push_paths", "pipelines:\n- name: build\n  entrypoint: Build\n  on:\n    push:\n      branches: [main]\n      paths: ['*.go', go.mod]\n", false},
		{"recursive_branch", "pipelines:\n- name: build\n  entrypoint: Build\n  on: {push: {branches: ['release/**']}}\n", false},
		{"negative_base_branch", "pipelines:\n- name: build\n  entrypoint: Build\n  on: {pull_request: {branches: ['!main']}}\n", false},
		{"unsupported_action", "pipelines:\n- name: build\n  entrypoint: Build\n  on: {pull_request: {actions: [labeled]}}\n", false},
		{"supported_action", "pipelines:\n- name: build\n  entrypoint: Build\n  on: {pull_request: {actions: [closed]}}\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "example.md"), []byte("```yaml\n"+tc.body+"```\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := checkYAMLConfigs(dir); got != tc.valid {
				t.Fatalf("valid = %v, want %v", got, tc.valid)
			}
		})
	}
}
