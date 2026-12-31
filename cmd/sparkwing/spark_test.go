package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
)

func writeSparkFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func joinProblems(problems []string) string {
	return strings.Join(problems, "\n")
}

func TestSparksLintAcceptsModulesManifest(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{
		"spark.json": `{
  "name": "my-sparks",
  "description": "monorepo of pipeline libraries",
  "author": "tester",
  "modules": [
    {"path": "docker", "module": "github.com/acme/my-sparks/docker", "description": "docker helpers"},
    {"path": "kube", "module": "github.com/acme/my-sparks/kube", "description": "kube helpers", "stability": "beta"}
  ]
}`,
		"docker/go.mod": "module github.com/acme/my-sparks/docker\n\ngo 1.26.0\n",
		"kube/go.mod":   "module github.com/acme/my-sparks/kube\n\ngo 1.26.0\n",
	})
	var err error
	out := captureStdout(t, func() { err = runSparksLintArgs([]string{"--path", dir, "-o", "pretty"}) })
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if !strings.Contains(out, "ok:") || !strings.Contains(out, "2 modules") {
		t.Errorf("unexpected output: %q", out)
	}
}

func TestSparksLintAcceptsPackagesManifest(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{
		"spark.json": `{
  "name": "my-sparks",
  "description": "one module, many packages",
  "author": "tester",
  "packages": [
    {"path": "docker", "description": "docker helpers"},
    {"path": "gitops", "description": "gitops helpers"}
  ]
}`,
		"go.mod":         "module github.com/acme/my-sparks\n\ngo 1.26.0\n",
		"docker/doc.go":  "package docker\n",
		"gitops/doc.go":  "package gitops\n",
		"unrelated/x.go": "package unrelated\n",
	})
	var err error
	out := captureStdout(t, func() { err = runSparksLintArgs([]string{"--path", dir, "-o", "pretty"}) })
	if err != nil {
		t.Fatalf("lint: %v", err)
	}
	if !strings.Contains(out, "2 packages") {
		t.Errorf("unexpected output: %q", out)
	}
}

func TestSparksLintRejectsPathFlagWithPositional(t *testing.T) {
	dir := t.TempDir()
	err := runSparksLintArgs([]string{"--path", dir, dir})
	if exitCodeFor(err) != 2 {
		t.Fatalf("want conflict error, got %v", err)
	}
}

func TestSparksLintModuleFieldRequired(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{"docker/go.mod": "module github.com/acme/my-sparks/docker\n"})
	problems := lintSparkEntries(dir, "modules", []sparkManifestEntry{
		{Path: "docker", Description: "docker helpers"},
	})
	if got := joinProblems(problems); !strings.Contains(got, "modules[0] (docker): 'module' is required") {
		t.Fatalf("want missing-module problem, got %q", got)
	}
}

func TestSparksLintModuleMustMatchGoMod(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{
		"docker/go.mod": "module github.com/acme/my-sparks/docker\n\ngo 1.26.0\n",
	})
	problems := lintSparkEntries(dir, "modules", []sparkManifestEntry{
		{Path: "docker", Module: "github.com/acme/my-sparks/dockerx", Description: "docker helpers"},
	})
	got := joinProblems(problems)
	if !strings.Contains(got, `'module' is "github.com/acme/my-sparks/dockerx"`) ||
		!strings.Contains(got, `declares "github.com/acme/my-sparks/docker"`) {
		t.Fatalf("want module mismatch problem, got %q", got)
	}
}

func TestSparksLintModuleWithoutGoModIsAccepted(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{"docker/doc.go": "package docker\n"})
	problems := lintSparkEntries(dir, "modules", []sparkManifestEntry{
		{Path: "docker", Module: "github.com/acme/my-sparks/docker", Description: "docker helpers"},
	})
	if len(problems) != 0 {
		t.Fatalf("want no problems, got %q", joinProblems(problems))
	}
}

func TestSparksLintEntryPathMustExist(t *testing.T) {
	dir := t.TempDir()
	problems := lintSparkEntries(dir, "modules", []sparkManifestEntry{
		{Path: "ghost", Module: "github.com/acme/my-sparks/ghost", Description: "not there"},
	})
	if got := joinProblems(problems); !strings.Contains(got, "modules[0] (ghost): directory") ||
		!strings.Contains(got, "does not exist") {
		t.Fatalf("want missing-directory problem, got %q", got)
	}
}

func TestSparksLintRejectsDuplicateEntryPaths(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{"docker/doc.go": "package docker\n"})
	problems := lintSparkEntries(dir, "packages", []sparkManifestEntry{
		{Path: "docker", Description: "one"},
		{Path: "docker", Description: "two"},
	})
	if got := joinProblems(problems); !strings.Contains(got, "packages[1] (docker): duplicate path; first seen at packages[0]") {
		t.Fatalf("want duplicate-path problem, got %q", got)
	}
}

func TestSparksLintRejectsModuleFieldInPackagesEntry(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{"docker/doc.go": "package docker\n"})
	problems := lintSparkEntries(dir, "packages", []sparkManifestEntry{
		{Path: "docker", Module: "github.com/acme/my-sparks/docker", Description: "docker helpers"},
	})
	if got := joinProblems(problems); !strings.Contains(got, "'module' belongs to a 'modules' entry") {
		t.Fatalf("want stray-module problem, got %q", got)
	}
}

func TestSparkManifestShape(t *testing.T) {
	pkgs := []sparkManifestEntry{{Path: "docker", Description: "d"}}
	mods := []sparkManifestEntry{{Path: "docker", Module: "m", Description: "d"}}
	cases := []struct {
		name        string
		manifest    sparkManifest
		wantField   string
		wantEntries int
		wantProblem string
	}{
		{"packages only", sparkManifest{Packages: pkgs}, "packages", 1, ""},
		{"modules only", sparkManifest{Modules: mods}, "modules", 1, ""},
		{"both", sparkManifest{Packages: pkgs, Modules: mods}, "packages", 0, "declares both 'packages' and 'modules'"},
		{"neither", sparkManifest{}, "packages", 0, "exactly one of 'packages'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			field, entries, problem := sparkManifestShape(tc.manifest)
			if field != tc.wantField || len(entries) != tc.wantEntries {
				t.Errorf("got field %q with %d entries, want %q with %d", field, len(entries), tc.wantField, tc.wantEntries)
			}
			if tc.wantProblem == "" && problem != "" {
				t.Errorf("unexpected problem: %q", problem)
			}
			if tc.wantProblem != "" && !strings.Contains(problem, tc.wantProblem) {
				t.Errorf("problem %q does not mention %q", problem, tc.wantProblem)
			}
		})
	}
}

func TestSparksUpdateRefusesName(t *testing.T) {
	root := writeSparkFixture(t, map[string]string{
		".sparkwing/sparkwing.yaml": "sparks:\n" +
			"  - name: libA\n    source: example.com/a\n    version: latest\n" +
			"  - name: libB\n    source: example.com/b\n    version: latest\n",
		".sparkwing/go.mod": "module example.com/project/.sparkwing\n\ngo 1.26.0\n",
	})

	err := runSparkwing([]string{"-C", root, "pipeline", "sparks", "update", "--name", "libA"})
	if err == nil {
		t.Fatal("expected --name to be refused")
	}
	if exitCodeFor(err) != 2 || !strings.Contains(err.Error(), "unknown flag --name") {
		t.Fatalf("refusal does not name the flag: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".sparkwing", ".resolved.mod")); statErr == nil {
		t.Fatal("refused update still wrote an overlay")
	}
}

func runIn(t *testing.T, dir string, run func([]string) error, args ...string) error {
	t.Helper()
	t.Chdir(dir)
	return run(args)
}

func TestSparksVerbsFindTheModuleFromASubdirectory(t *testing.T) {
	root := writeSparkFixture(t, map[string]string{
		".sparkwing/sparkwing.yaml": "pipelines: []\n",
		".sparkwing/go.mod":         "module example.com/project/.sparkwing\n\ngo 1.26.0\n",
		"services/api/README":       "x\n",
	})
	err := runSparkwing([]string{"-C", filepath.Join(root, "services", "api"), "pipeline", "sparks", "update"})
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, ".sparkwing", "sparkwing.yaml")+" has no libraries") {
		t.Fatalf("sparks update from a subdirectory = %v, want it to reach the manifest above", err)
	}
}

func TestSparksAddNeverAdoptsTheRuntimeHome(t *testing.T) {
	home := t.TempDir()
	runtimeHome := filepath.Join(home, ".sparkwing")
	t.Setenv("HOME", home)
	t.Setenv("SPARKWING_HOME", runtimeHome)
	if err := os.MkdirAll(runtimeHome, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(runtimeHome, "sparkwing.yaml")
	if err := os.WriteFile(marker, []byte("sparks: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(home, "code", "app")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	err := runIn(t, checkout, runSparksAddArgs, "--source", "example.com/lib")
	if err == nil || !strings.Contains(err.Error(), "no .sparkwing/ project") {
		t.Fatalf("sparks add in an uninitialized checkout = %v, want a refusal naming the missing project", err)
	}
	if body, _ := os.ReadFile(marker); string(body) != "sparks: []\n" {
		t.Fatalf("the runtime home's sparkwing.yaml was rewritten: %q", body)
	}
	if _, ok, _ := nearestDotSparkwing(checkout); ok {
		t.Fatal("discovery accepted the runtime home as a project")
	}
}

func TestDiscoveryStopsAtAnUnreadableNestedProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not deny directory reads on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 directory")
	}
	root := writeSparkFixture(t, map[string]string{
		".sparkwing/sparkwing.yaml":     "sparks: []\n",
		"app/.sparkwing/sparkwing.yaml": "sparks: []\n",
		"app/src/README":                "x\n",
	})
	nested := filepath.Join(root, "app", ".sparkwing")
	if err := os.Chmod(nested, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(nested, 0o755) })
	err := runIn(t, filepath.Join(root, "app", "src"), runSparksAddArgs, "--source", "example.com/lib")
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("sparks add under an unreadable project = %v, want the inspection error", err)
	}
	if body, _ := os.ReadFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml")); string(body) != "sparks: []\n" {
		t.Fatalf("the ancestor project's sparkwing.yaml was rewritten: %q", body)
	}
}

func TestSparksListPlainReportsAFailedResolution(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/example.com/ok/") {
			if _, err := io.WriteString(w, "v1.2.3\n"); err != nil {
				t.Error(err)
			}
			return
		}
		http.Error(w, "proxy down", http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("GOPROXY", proxy.URL)
	t.Setenv("GOPRIVATE", "none.invalid")
	t.Chdir(writeSparkFixture(t, map[string]string{
		".sparkwing/go.mod": "module example.com/fixture\n",
		".sparkwing/sparkwing.yaml": "sparks:\n  - name: down\n    source: example.com/down\n    version: ^v1.0.0\n" +
			"  - name: lost\n    source: example.com/lost\n    version: ^v1.0.0\n" +
			"  - name: ok\n    source: example.com/ok\n    version: ^v1.0.0\n",
	}))
	inv, err := clisurface.Parse("sparkwing", []string{"pipeline", "sparks", "list", "-o", "plain"})
	if err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() { err = runSparksList(inv) })
	if err == nil || !strings.HasPrefix(err.Error(), "down (example.com/down): ") || !strings.Contains(err.Error(), "\nlost (example.com/lost): ") {
		t.Fatalf("plain list error = %v, want both libraries that did not resolve", err)
	}
	if out != "ok\texample.com/ok\tv1.2.3\n" {
		t.Fatalf("plain list = %q, want only the resolved library", out)
	}
}

func TestSparksLintRefusesContentAfterTheManifest(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{
		"spark.json": `{"name": "s", "description": "d", "author": "a", "packages": [{"path": "p", "description": "d"}]} trailing`,
		"p/p.go":     "package p\n",
	})
	if err := runSparksLintArgs([]string{"--path", dir}); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("lint with trailing text = %v, want invalid JSON", err)
	}
}

func TestSparksLintKeepsTheCauseOfAFailedRead(t *testing.T) {
	dir := writeSparkFixture(t, map[string]string{"file": "x\n", "docker/go.mod/keep": "x\n"})
	loops := runtime.GOOS != "windows"
	if loops {
		for _, name := range []string{"loop", "spark.json"} {
			if err := os.Symlink(name, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, goModErr := os.ReadFile(filepath.Join(dir, "docker", "go.mod"))
	_, loopErr := os.Stat(filepath.Join(dir, "loop"))
	for _, tc := range []struct{ name, path, want string }{
		{"entry is a file", "file", filepath.Join(dir, "file") + " is not a directory"},
		{"unreadable go.mod", "docker", fmt.Sprintf("cannot read go.mod: %v", goModErr)},
		{"uninspectable entry", "loop", fmt.Sprintf("cannot inspect directory: %v", loopErr)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.path == "loop" && !loops {
				t.Skip("needs a symbolic link")
			}
			got := lintSparkEntries(dir, "modules", []sparkManifestEntry{{Path: tc.path, Module: "example.com/lib", Description: "d"}})
			if want := []string{"modules[0] (" + tc.path + "): " + tc.want}; !slices.Equal(got, want) {
				t.Fatalf("problems = %q, want %q", got, want)
			}
		})
	}
	t.Run("uninspectable manifest", func(t *testing.T) {
		if !loops {
			t.Skip("needs a symbolic link")
		}
		_, want := os.Stat(filepath.Join(dir, "spark.json"))
		if err := runSparksLintArgs([]string{"--path", dir}); !errors.Is(err, syscall.ELOOP) || !strings.Contains(err.Error(), want.Error()) {
			t.Fatalf("lint = %v, want %v", err, want)
		}
	})
}
