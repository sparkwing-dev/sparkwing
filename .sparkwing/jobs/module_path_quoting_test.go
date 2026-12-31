//go:build !windows

package jobs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTestModule(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{"go.mod": "module " + name + "\n\ngo 1.26\n", "main.go": "package main\n\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestModuleDirectoryReachesBashLiterally(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mod$HOME`false`")
	writeTestModule(t, dir, "example.com/literal")

	packages, err := modulePackageArgs(newTestContext(t), dir, false)

	if err != nil || !slices.Equal(packages, []string{`"example.com/literal"`}) {
		t.Fatalf("modulePackageArgs = %v, %v; want the package of the directory as named", packages, err)
	}
}

func TestLocalSparksCoreCanLiveUnderAPathWithASpace(t *testing.T) {
	core := filepath.Join(t.TempDir(), "my checkouts", "sparks-core")
	writeTestModule(t, core, "example.com/core")
	pipelines := filepath.Join(t.TempDir(), ".sparkwing")
	writeTestModule(t, pipelines, "example.com/pipelines")

	if err := pinLocalSparksCore(newTestContext(t), pipelines, map[string]string{"example.com/core": core}); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(pipelines, "go.mod")); err != nil || !strings.Contains(string(body), core) {
		t.Fatalf("go.mod = %s, %v; want the local checkout", body, err)
	}
}
