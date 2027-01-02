//go:build !windows

package bincache

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type failedCompileWriter struct{}

func (failedCompileWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestCompilePipelineUsesCapturedToolAndDiagnostics(t *testing.T) {
	bin := t.TempDir()
	tool := filepath.Join(bin, "go")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nprintf 'captured Go output\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	options := CompileOptions{Environment: []string{"PATH=" + bin, "GOWORK=off"}}
	var out bytes.Buffer
	options.Diagnostics = &out
	if err := CompilePipeline(t.Context(), dir, filepath.Join(t.TempDir(), "pipeline"), options); err != nil || out.String() != "captured Go output\n" {
		t.Fatalf("captured compiler: error=%v output=%q", err, &out)
	}
	options.Diagnostics = failedCompileWriter{}
	if err := CompilePipeline(t.Context(), dir, filepath.Join(t.TempDir(), "pipeline"), options); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("lost compiler diagnostic error: %v", err)
	}
}

func TestGoCommandsRequireExplicitInputs(t *testing.T) {
	for _, options := range []CompileOptions{{}, {Environment: os.Environ()}, {Diagnostics: io.Discard}} {
		if err := CompilePipeline(t.Context(), t.TempDir(), "unused", options); err == nil {
			t.Fatal("compiler inferred missing inputs")
		}
		if err := runGo(t.Context(), t.TempDir(), nil, options); err == nil {
			t.Fatal("Go command inferred missing inputs")
		}
		if err := MaterializePipeline(t.Context(), t.TempDir(), "unused", options); err == nil {
			t.Fatal("materialization inferred missing inputs")
		}
	}
	options := CompileOptions{Environment: []string{"PATH=" + t.TempDir()}, Diagnostics: io.Discard}
	if err := CompilePipeline(t.Context(), t.TempDir(), "unused", options); err == nil || !strings.Contains(err.Error(), "Go 1.26+") {
		t.Fatalf("missing captured compiler: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	options.Environment = os.Environ()
	if err := CompilePipeline(ctx, t.TempDir(), "unused", options); !errors.Is(err, context.Canceled) {
		t.Fatalf("compiler ignored cancellation: %v", err)
	}
}

func TestPipelineBuildsWithoutCgoUnlessTheEnvironmentAsks(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\n"+fakeGoEnvProbe+"if [ \"$1\" = build ]; then printf 'CGO_ENABLED=%s\\n' \"$CGO_ENABLED\"; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := newPipelineDir(t)
	build := func(extra ...string) string {
		t.Helper()
		env := append([]string{"PATH=" + bin, "GOWORK=off"}, extra...)
		var out bytes.Buffer
		if err := CompilePipeline(t.Context(), dir, filepath.Join(t.TempDir(), "pipeline"), CompileOptions{Environment: env, Diagnostics: &out}); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}
	unset := build()
	off := build("CGO_ENABLED=0")
	on := build("CGO_ENABLED=1")
	if unset != "CGO_ENABLED=0" || off != "CGO_ENABLED=0" || on != "CGO_ENABLED=1" {
		t.Fatalf("compiler saw unset=%q off=%q on=%q", unset, off, on)
	}
}

func TestCompilePipeline_PassesTrimpathAndStrips(t *testing.T) {
	log := installFakeGo(t)
	dir := newPipelineDir(t)
	if err := CompilePipeline(context.Background(), dir, filepath.Join(t.TempDir(), "bin", "pipelines"), CompileOptions{Environment: os.Environ(), Diagnostics: os.Stderr}); err != nil {
		t.Fatalf("CompilePipeline: %v", err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read argv log: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	for _, want := range []string{"-trimpath", "-ldflags -s -w"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %s in the build argv, got: %q", want, got)
		}
	}
}
