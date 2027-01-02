package bincache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/testshell"
)

func newPipelineDir(t *testing.T) string {
	t.Helper()
	testshell.UsePath(t, "go", "git")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/pipeline\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	return dir
}

func installFakeGo(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	log := filepath.Join(binDir, "argv.log")
	if installNativeFakeGo(t, binDir, log, false, "", "") {
		return log
	}
	script := "#!/bin/sh\n" + fakeGoEnvProbe + "printf '%s\\n' \"$*\" >> " + log + "\n" +
		"while [ $# -gt 0 ]; do\n" +
		"  if [ \"$1\" = \"-o\" ]; then\n" +
		"    shift\n" +
		"    : > \"$1\"\n" +
		"    break\n" +
		"  fi\n" +
		"  shift\n" +
		"done\n" +
		"exit 0\n"
	bin := filepath.Join(binDir, "go")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestCompilePipeline_NoOverlay_PlainGoBuild(t *testing.T) {
	log := installFakeGo(t)
	dir := newPipelineDir(t)
	dest := filepath.Join(t.TempDir(), "bin", "pipelines")
	if err := CompilePipeline(context.Background(), dir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
		t.Fatalf("CompilePipeline: %v", err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	if strings.Contains(got, "-modfile=") {
		t.Fatalf("expected plain `go build` without -modfile, got: %q", got)
	}
	if !strings.Contains(got, "build") || !strings.Contains(got, "-o") {
		t.Fatalf("expected `build ... -o ...`, got: %q", got)
	}
}

func TestCompilePipeline_WithOverlay_UsesModfile(t *testing.T) {
	log := installFakeGo(t)
	dir := newPipelineDir(t)
	overlay := filepath.Join(dir, ".resolved.mod")
	if err := os.WriteFile(overlay, []byte("module overlay\n"), 0o644); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "bin", "pipelines")
	if err := CompilePipeline(context.Background(), dir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
		t.Fatalf("CompilePipeline: %v", err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	want := "-modfile=" + overlay
	if !strings.Contains(got, want) {
		t.Fatalf("expected %q in args, got: %q", want, got)
	}
}

func TestCompilePipeline_WithOverlayAndGoWork_SkipsModfile(t *testing.T) {
	log := installFakeGo(t)
	t.Setenv("GOWORK", "")
	dir := newPipelineDir(t)
	overlay := filepath.Join(dir, ".resolved.mod")
	if err := os.WriteFile(overlay, []byte("module overlay\n"), 0o644); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	work := filepath.Join(dir, "go.work")
	if err := os.WriteFile(work, []byte("go 1.26\nuse .\n"), 0o644); err != nil {
		t.Fatalf("write go.work: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "bin", "pipelines")
	if err := CompilePipeline(context.Background(), dir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
		t.Fatalf("CompilePipeline: %v", err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	if strings.Contains(got, "-modfile=") {
		t.Fatalf("expected -modfile to be omitted when go.work is present, got: %q", got)
	}
}

func TestCompilePipeline_WithGoWorkAndGoworkOff_UsesModfile(t *testing.T) {
	log := installFakeGo(t)
	t.Setenv("GOWORK", "off")
	dir := newPipelineDir(t)
	overlay := filepath.Join(dir, ".resolved.mod")
	if err := os.WriteFile(overlay, []byte("module overlay\n"), 0o644); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	work := filepath.Join(dir, "go.work")
	if err := os.WriteFile(work, []byte("go 1.26\nuse .\n"), 0o644); err != nil {
		t.Fatalf("write go.work: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "bin", "pipelines")
	if err := CompilePipeline(context.Background(), dir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
		t.Fatalf("CompilePipeline: %v", err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	if !strings.Contains(got, "-modfile="+overlay) {
		t.Fatalf("expected -modfile to be honored when GOWORK=off, got: %q", got)
	}
}

func installFakeGoLoggingEnv(t *testing.T) string {
	t.Helper()
	binDir := t.TempDir()
	log := filepath.Join(binDir, "argv.log")
	if installNativeFakeGo(t, binDir, log, true, "", "") {
		return log
	}
	script := "#!/bin/sh\n" + fakeGoEnvProbe +
		"printf 'ARGV %s\\n' \"$*\" >> " + log + "\n" +
		"printf 'GOWORK %s\\n' \"${GOWORK}\" >> " + log + "\n" +
		"while [ $# -gt 0 ]; do\n" +
		"  if [ \"$1\" = \"-o\" ]; then\n" +
		"    shift\n" +
		"    : > \"$1\"\n" +
		"    break\n" +
		"  fi\n" +
		"  shift\n" +
		"done\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "go"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestCompilePipeline_NonCoveringGoWork_IgnoredAndModfileHonored(t *testing.T) {
	log := installFakeGoLoggingEnv(t)
	t.Setenv("GOWORK", "")
	root := t.TempDir()
	pipelineDir := filepath.Join(root, "project", ".sparkwing")
	if err := os.MkdirAll(pipelineDir, 0o755); err != nil {
		t.Fatalf("mkdir pipeline: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pipelineDir, "go.mod"), []byte("module example.com/pipeline\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pipelineDir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	overlay := filepath.Join(pipelineDir, ".resolved.mod")
	if err := os.WriteFile(overlay, []byte("module overlay\n"), 0o644); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.26\n\nuse ./other\n"), 0o644); err != nil {
		t.Fatalf("write go.work: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "bin", "pipelines")
	if err := CompilePipeline(context.Background(), pipelineDir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
		t.Fatalf("CompilePipeline: %v", err)
	}
	got := strings.TrimSpace(string(mustReadFile(t, log)))
	if !strings.Contains(got, "-modfile="+overlay) {
		t.Errorf("expected -modfile honored when the enclosing go.work does not cover the module, got:\n%s", got)
	}
	if !strings.Contains(got, "GOWORK off") {
		t.Errorf("expected the non-covering workspace disabled via GOWORK=off, got:\n%s", got)
	}
}

func TestCompilePipeline_CoveringGoWork_Honored(t *testing.T) {
	log := installFakeGoLoggingEnv(t)
	t.Setenv("GOWORK", "")
	root := t.TempDir()
	pipelineDir := filepath.Join(root, "svc")
	if err := os.MkdirAll(pipelineDir, 0o755); err != nil {
		t.Fatalf("mkdir pipeline: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pipelineDir, "go.mod"), []byte("module example.com/pipeline\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatalf("write go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pipelineDir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	overlay := filepath.Join(pipelineDir, ".resolved.mod")
	if err := os.WriteFile(overlay, []byte("module overlay\n"), 0o644); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.26\n\nuse ./svc\n"), 0o644); err != nil {
		t.Fatalf("write go.work: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "bin", "pipelines")
	if err := CompilePipeline(context.Background(), pipelineDir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
		t.Fatalf("CompilePipeline: %v", err)
	}
	got := strings.TrimSpace(string(mustReadFile(t, log)))
	if strings.Contains(got, "-modfile=") {
		t.Errorf("expected -modfile skipped when the workspace covers the module, got:\n%s", got)
	}
	if strings.Contains(got, "GOWORK off") {
		t.Errorf("expected a covering workspace left in force, but it was disabled:\n%s", got)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func installFailingGo(t *testing.T, stderrLine, stdoutLine string) {
	t.Helper()
	binDir := t.TempDir()
	if installNativeFakeGo(t, binDir, "", false, stdoutLine, stderrLine) {
		return
	}
	script := "#!/bin/sh\n" + fakeGoEnvProbe +
		"printf '%s\\n' " + shQuote(stdoutLine) + "\n" +
		"printf '%s\\n' " + shQuote(stderrLine) + " 1>&2\n" +
		"exit 1\n"
	bin := filepath.Join(binDir, "go")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake go: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func TestCompilePipeline_FailureCapturesStdoutAndStderr(t *testing.T) {
	const wantStderr = "go: go.mod requires go >= 9.99.0"
	const wantStdout = "./pipeline.go:7:2: undefined: Foo"
	installFailingGo(t, wantStderr, wantStdout)
	dir := newPipelineDir(t)
	dest := filepath.Join(t.TempDir(), "bin", "pipelines")

	err := CompilePipeline(context.Background(), dir, dest, CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr})
	if err == nil {
		t.Fatal("expected CompilePipeline to fail")
	}
	var ce *compileError
	if !errors.As(err, &ce) {
		t.Fatalf("expected *CompileError, got %T: %v", err, err)
	}
	out := string(ce.Output)
	if !strings.Contains(out, wantStderr) {
		t.Errorf("captured output missing stderr line %q:\n%s", wantStderr, out)
	}
	if !strings.Contains(out, wantStdout) {
		t.Errorf("captured output missing stdout line %q:\n%s", wantStdout, out)
	}
	if !strings.HasPrefix(err.Error(), "compile .sparkwing/:") {
		t.Errorf("expected terse wrapper prefix, got: %q", err.Error())
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

const fakeGoEnvProbe = `if [ "$1" = env ]; then
  if [ "$2" = -json ]; then printf '{"GOVERSION":"go1.26.6"}\n'; else printf 'auto\ngo1.26.6\noff\n'; fi
  exit 0
fi
`
