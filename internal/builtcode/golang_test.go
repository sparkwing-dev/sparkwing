package builtcode

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/testshell"
)

func TestGo(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	output := func(out string, err error) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(out), err }
	}
	if got := Go(missing, "1", func() ([]byte, error) { t.Fatal("read with cgo"); return nil, nil }); got != (Measured{Unknown: "CGO_ENABLED=1: the C compiler, headers and system linker cannot be named"}) {
		t.Fatalf("cgo: %+v", got)
	}
	for name, tt := range map[string]struct {
		read func() ([]byte, error)
		want string
	}{
		"fails":     {output("", errors.New("exit status 1")), "go tool buildid: exit status 1"},
		"nothing":   {output(" \n", nil), "go tool buildid printed no build ID for the compiled program"},
		"malformed": {output("abc\n", nil), "go tool buildid printed a malformed build ID for the compiled program"},
	} {
		if got := Go(missing, "0", tt.read); got != (Measured{Unknown: tt.want}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := Go(missing, "0", output("a/b/c/d\n", nil)); got != (Measured{Measure: "a/b/c/d"}) {
		t.Fatalf("unreadable program: %+v", got)
	}
}

func TestGoReadsTheBuildLineOfACompiledProgram(t *testing.T) {
	testshell.UsePath(t, "go")
	dir := t.TempDir()
	for path, body := range map[string]string{"go.mod": "module fixture\ngo 1.26\n", "main.go": "package main\nfunc main() {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	program := filepath.Join(dir, "program")
	build := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-tags", "fixturetag", "-ldflags", "-s -w", "-o", program, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got := Go(program, "0", func() ([]byte, error) { return []byte("a/b/c/d"), nil }).Host
	fields := strings.Fields(got)
	if len(fields) < 3 || !strings.HasPrefix(fields[0], "go") || fields[1] != runtime.GOOS+"/"+runtime.GOARCH ||
		!slices.Contains(fields, "-tags=fixturetag") || strings.Contains(got, "GOOS=") || strings.Contains(got, "CGO_ENABLED") {
		t.Fatalf("host: %q", got)
	}
	if level := map[string]string{"amd64": "GOAMD64=", "arm64": "GOARM64="}[runtime.GOARCH]; level != "" && !strings.Contains(got, " "+level) {
		t.Fatalf("host holds no processor level: %q", got)
	}
}
