package bincache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/testshell"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
)

func newCheckout(t *testing.T, root string) (pipelineDir string) {
	t.Helper()
	testshell.UsePath(t, "go", "git")
	writeFile(t, filepath.Join(root, "lib", "go.mod"), "module example.com/lib\n\ngo 1.22\n")
	writeFile(t, filepath.Join(root, "lib", "lib.go"), "package lib\n\nfunc Answer() int { return 42 }\n")

	pipelineDir = filepath.Join(root, ".sparkwing")
	writeFile(t, filepath.Join(pipelineDir, "go.mod"),
		"module example.com/pipeline\n\ngo 1.22\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n")
	writeFile(t, filepath.Join(pipelineDir, "main.go"),
		"package main\n\nimport \"example.com/lib\"\n\nfunc main() { _ = lib.Answer() }\n")
	return pipelineDir
}

func TestCompilePipeline_IdenticalBinariesAcrossCheckoutPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles with the real toolchain")
	}
	testenv.Tool(t, "go")

	sum := func(pipelineDir string) string {
		t.Helper()
		dest := filepath.Join(t.TempDir(), "pipelines")
		if err := CompilePipeline(context.Background(), pipelineDir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
			t.Fatalf("CompilePipeline(context.Background(), %s): %v", pipelineDir, err)
		}
		f, err := os.Open(dest)
		if err != nil {
			t.Fatalf("open %s: %v", dest, err)
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			t.Fatalf("hash %s: %v", dest, err)
		}
		return hex.EncodeToString(h.Sum(nil))
	}

	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-buildvcs=false")

	a, b := newCheckout(t, t.TempDir()), newCheckout(t, t.TempDir())
	if sumA, sumB := sum(a), sum(b); sumA != sumB {
		t.Fatalf("identical checkouts must compile to identical bytes:\n  %s %s\n  %s %s", sumA, a, sumB, b)
	}
}
