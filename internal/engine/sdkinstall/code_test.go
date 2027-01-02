package sdkinstall

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/builtcode"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/testshell"
	"github.com/sparkwing-dev/sparkwing/pkg/gitenv/testgit"
)

func installFixture(t *testing.T) {
	t.Helper()
	testshell.UsePath(t, "go", "git")
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("SPARKWING_HOME", filepath.Join(root, "home"))
	t.Setenv("GOMODCACHE", filepath.Join(root, "modules"))
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -modcacherw")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOSUMDB", "off")
	proxy := filepath.Join(root, "proxy")
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	writeProxyModule(t, proxy, engine.GoModule, "v0.20.0", "package sdk\n")
}

func measureProgram(t *testing.T, dir string) builtcode.Measured {
	t.Helper()
	request, err := json.Marshal(engine.SDKInstallRequest{Directory: dir, SDK: engineid.GoSDK, ExecutableDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var output, diagnostics bytes.Buffer
	if err := Run(t.Context(), bytes.NewReader(request), &output, &diagnostics); err != nil {
		t.Fatalf("%v: %s", err, &diagnostics)
	}
	var command engine.SDKCommand
	if err := json.Unmarshal(output.Bytes(), &command); err != nil {
		t.Fatal(err)
	}
	var measured builtcode.Measured
	if err := json.Unmarshal(command.Code, &measured); err != nil {
		t.Fatalf("reply %s: %v", &output, err)
	}
	return measured
}

const measuredProgram = "package main\nimport _ \"" + engine.GoModule + "\"\nfunc main(){ println(\"one\") }\n"

func writeMeasuredProgram(t *testing.T, dir string) {
	t.Helper()
	writeInput(t, dir, "go.mod", []byte("module fixture\ngo 1.26\nrequire "+engine.GoModule+" v0.20.0\n"))
	writeInput(t, dir, "main.go", []byte(measuredProgram))
}

func TestSDKInstallMeasuresTheProgramItCompiled(t *testing.T) {
	installFixture(t)
	dir := t.TempDir()
	writeMeasuredProgram(t, dir)
	t.Setenv("CGO_ENABLED", "0")
	first := measureProgram(t, dir)
	if len(strings.Split(first.Measure, "/")) != 4 || first.Unknown != "" || !strings.HasPrefix(first.Host, "go") {
		t.Fatalf("measured %+v", first)
	}
	if second := measureProgram(t, dir); second != first {
		t.Fatalf("a second build measured %+v, the first %+v", second, first)
	}
	t.Setenv("CGO_ENABLED", "1")
	if got := measureProgram(t, dir); got.Measure != "" || !strings.HasPrefix(got.Unknown, "CGO_ENABLED=1: ") {
		t.Fatalf("with cgo measured %+v", got)
	}
}

func TestSDKInstallMeasureIgnoresGitState(t *testing.T) {
	installFixture(t)
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -buildvcs=true")
	for name, tt := range map[string]struct {
		change func(t *testing.T, root, dir string)
		same   bool
	}{
		"reworded commit": {same: true, change: func(t *testing.T, root, _ string) {
			gitIn(t, root, "commit", "--amend", "-m", "other")
		}},
		"untracked file at the root": {same: true, change: func(t *testing.T, root, _ string) {
			writeInput(t, root, "stray.txt", []byte("stray"))
		}},
		"uncommitted edit outside the pipeline": {same: true, change: func(t *testing.T, root, _ string) {
			writeInput(t, root, "notes.txt", []byte("edited"))
		}},
		"one byte in a body": {change: func(t *testing.T, _, dir string) {
			writeInput(t, dir, "main.go", []byte(strings.Replace(measuredProgram, "one", "onf", 1)))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, ".sparkwing")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeMeasuredProgram(t, dir)
			writeInput(t, root, "notes.txt", []byte("notes"))
			gitIn(t, root, "init", "-q")
			// safety: the first install writes go.sum, which must be committed for the baseline tree to be clean.
			measureProgram(t, dir)
			gitIn(t, root, "add", ".")
			gitIn(t, root, "commit", "-q", "-m", "first")
			before := measureProgram(t, dir)
			tt.change(t, root, dir)
			after := measureProgram(t, dir)
			if before.Measure == "" || after.Measure == "" {
				t.Fatalf("unmeasured: %+v then %+v", before, after)
			}
			if (before.Measure == after.Measure) != tt.same {
				t.Fatalf("measured %s then %s, want equal=%v", before.Measure, after.Measure, tt.same)
			}
		})
	}
}

func gitIn(t *testing.T, root string, args ...string) {
	t.Helper()
	command := testgit.Command("git", append([]string{"-C", root, "-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
