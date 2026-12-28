package main

import (
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/gatescope"
)

func TestStaleNamesRejectsACommentThatOutlivedItsExportedSymbol(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		line      int
	}{
		{"function", "// Weigh returns the parcel weight.\nfunc weigh() {}\n", 3},
		{"method", "type depot struct{}\n\n// Weigh returns the parcel weight.\nfunc (depot) weigh() {}\n", 5},
		{"type", "// Depot holds parcels.\ntype depot struct{}\n", 3},
		{"grouped value", "var (\n\t// Limit caps a shelf.\n\tlimit = 3\n)\n", 4},
		{"exported symbol", "// Weigh returns the parcel weight.\nfunc Weigh() {}\n", 0},
		{"tagged comment", "// safety: Weigh rounds up.\nfunc weigh() {}\n", 0},
		{"another first word", "// Weighing rounds up.\nfunc weigh() {}\n", 0},
		{"blank name", "// _ proves the interface.\nvar _ = 1\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeSource(t, filepath.Join(root, "depot.go"), "package depot\n\n"+tc.src)
			got, err := staleNames(root, gatescope.Walk)
			if err != nil {
				t.Fatal(err)
			}
			if tc.line == 0 && len(got) != 0 || tc.line != 0 && (len(got) != 1 || got[0].line != tc.line) {
				t.Fatalf("violations = %+v, want line %d (0 means none)", got, tc.line)
			}
		})
	}
}

func TestStaleNamesReportsAFileItCannotParse(t *testing.T) {
	root := t.TempDir()
	writeSource(t, filepath.Join(root, "broken.go"), "package depot\n\nfunc broken( {\n")
	if _, err := staleNames(root, gatescope.Walk); err == nil {
		t.Fatal("an unreadable file passed the whole-tree rule unjudged")
	}
}

func TestJudgeAppliesTheStaleNameRuleOutsideTheDiff(t *testing.T) {
	root := t.TempDir()
	writeSource(t, filepath.Join(root, "depot.go"), "package depot\n\n// Weigh returns the parcel weight.\nfunc weigh() {}\n")
	for name, added := range map[string]map[string]map[int]bool{
		"comment line untouched": {},
		"comment line added":     {"depot.go": {3: true}},
		"unscoped":               nil,
	} {
		got, _, err := judge(root, added, gatescope.Walk)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Errorf("%s: violations = %+v, want the stale comment once", name, got)
		}
	}
}
