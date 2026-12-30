package main

import (
	"path/filepath"
	"testing"
)

//sparkwing:critical
func TestRepositoryRulesNameCodeThatExists(t *testing.T) {
	if !checkRuleNames(filepath.Join("..", "..")) {
		t.Fatal("a rule in CONTRIBUTING.md is repeated or names code that is gone")
	}
}

func TestRuleNamesFailOnAPlantedMistake(t *testing.T) {
	const good = "| Rule | `a.go`: `Ledger.Submit` | `a_test.go`: `TestSubmit` |\n"
	for _, tc := range []struct {
		name, rules string
		ok          bool
	}{
		{"names that exist", good, true},
		{"deleted test", "| Rule | `a.go`: `Submit` | `TestDeleted` |\n", false},
		{"renamed owner", "| Rule | `a.go`: `Ledger.Grant` | `TestSubmit` |\n", false},
		{"deleted file", "| Rule | `gone.go`: `Submit` | `TestSubmit` |\n", false},
		{"deleted file in a directory", "| Rule | `pkg/sub/gone.go`: `Submit` | `TestSubmit` |\n", false},
		{"deleted directory", "| Rule | `pkg/gone/` | `TestSubmit` |\n", false},
		{"deleted pattern", "| Rule | `pkg/*/gone.yaml` | `TestSubmit` |\n", false},
		{"deleted test with a subtest", "| Rule | `a.go` | `TestDeleted/case` |\n", false},
		{"deleted method", "| Rule | `a.go`: `(*Ledger).Grant` | `TestSubmit` |\n", false},
		{"deleted function call", "| Rule | `a.go`: `Grant()` | `TestSubmit` |\n", false},
		{"test named only in a comment", "| Rule | `a.go` | `TestRetired` |\n", false},
		{"every form that exists", "| Rule | `pkg/sub/b.go`, `sub/b.go`, `pkg/sub/`, `pkg/*/b.go`, `*b.go`: `(*Ledger).Submit`, `Submit()`, `net/http`, `--flag` | `TestSubmit/case` |\n", true},
		{"repeated rule", good + good, false},
		{"name in the rule text", "| `anything` | `a.go`: `Submit` | `TestSubmit` |\n", true},
		{"prose", "Run `anything` first.\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeRepoFile(t, root, "a.go", "package a\n\ntype Ledger struct{}\n\nfunc (Ledger) Submit() {}\n")
			writeRepoFile(t, root, "a_test.go", "package a\n\n// TestRetired is gone.\nfunc TestSubmit(t *testing.T) {}\n")
			writeRepoFile(t, root, filepath.Join("pkg", "sub", "b.go"), "package sub\n")
			writeRepoFile(t, root, "CONTRIBUTING.md", tc.rules)
			trackSources(t, root)
			if got := checkRuleNames(root); got != tc.ok {
				t.Fatalf("checkRuleNames = %t, want %t for:\n%s", got, tc.ok, tc.rules)
			}
		})
	}
}
