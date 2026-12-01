//go:build !windows

package bincache

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMaterializePipelineRefusesChangedCompilerInputs(t *testing.T) {
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-buildvcs=false -p=1")
	t.Setenv("SPARKWING_HOME", t.TempDir())
	dir := newPipelineDir(t)
	source := filepath.Join(dir, "main.go")
	original := "package main\nfunc main(){print(\"original\")}\n"
	writeFile(t, source, original)
	gate := filepath.Join(t.TempDir(), "once")
	writeFile(t, gate, "ready")
	wrapper := t.TempDir()
	script := "#!/bin/sh\nset -e\n" +
		"if [ \"$1\" = build ] && [ -s " + shQuote(gate) + " ]; then\n" +
		"printf 'package main\\nfunc main(){print(\"changed\")}\\n' > " + shQuote(source) + "\n" +
		": > " + shQuote(gate) + "\n" +
		"fi\nexec " + shQuote(realGo) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapper, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))
	lease, published, err := MaterializePipeline(t.Context(), dir, CompileOptions{Environment: os.Environ(), Diagnostics: io.Discard})
	if lease != nil {
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(err, ErrUnstableInputs) || published || lease != nil {
		t.Errorf("changed compiler inputs: lease=%v published=%t error=%v; want ErrUnstableInputs without publication", lease, published, err)
	}
	info, err := os.Stat(gate)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 0 {
		t.Fatal("source edit did not reach the compiler")
	}
	writeFile(t, source, original)
	if out, built := materializeFixture(t, dir); out != "original" || !built {
		t.Fatalf("restored source = %q compiled=%t; want original and a rebuild", out, built)
	}
}
