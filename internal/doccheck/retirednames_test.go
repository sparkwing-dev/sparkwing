package main

import (
	"path/filepath"
	"testing"
)

func TestRepositoryDocsMentionNoRetiredNames(t *testing.T) {
	if !checkRetiredNames(filepath.Join("..", "..")) {
		t.Fatal("docs, help text or current design docs name a retired surface")
	}
}

func TestRetiredNamesFailOnAPlantedMention(t *testing.T) {
	guide, page := filepath.Join("docs", "guide.md"), filepath.Join("web", "src", "app", "cluster", "page.tsx")
	for _, tc := range []struct {
		file, text string
		ok         bool
	}{
		{guide, "set `--free-team-slots` on the controller", false},
		{guide, "export SPARKWING_LOCAL_ONLY=1", false},
		{guide, "`--free-team-slots-extra` is a different flag", true},
		{guide, "SPARKWING_LOCAL_ONLY_X is not the retired variable", true},
		{page, "sparkwing-runner agent --config config.yaml", false},
		{page, "sparkwing-runner start --config config.yaml", true},
	} {
		root := t.TempDir()
		writeRepoFile(t, root, guide, "")
		writeRepoFile(t, root, page, "")
		writeRepoFile(t, root, tc.file, tc.text)
		if got := checkRetiredNames(root); got != tc.ok {
			t.Errorf("%q: passed=%v, want %v", tc.text, got, tc.ok)
		}
	}
}
