package repos

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPipelineNamesForRepoReadsTheProjectFile(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".sparkwing"), 0o700); err != nil {
		t.Fatal(err)
	}
	project := "pipelines:\n  - name: build\n    entrypoint: Build\n  - name: secret\n    entrypoint: Secret\n    hidden: true\n  - name: ship\n    entrypoint: Ship\n"
	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"), []byte(project), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err := PipelineNamesForRepo(t.Context(), root)
	if err != nil || !slices.Equal(names, []string{"build", "ship"}) {
		t.Fatalf("names=%v err=%v", names, err)
	}
	if _, err := PipelineNamesForRepo(t.Context(), t.TempDir()); err == nil {
		t.Fatal("a directory without a project listed pipelines")
	}
}
