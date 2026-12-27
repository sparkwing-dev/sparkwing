package jobs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

// safety: the fixture imports os/exec under an alias, the case the deleted
// spawn guard covered, and checks the per-path exclusions keep the rule.
func TestLintRefusesRawProcessConstructorsOutsideProcenv(t *testing.T) {
	spawn := "package %s\n\nimport run \"os/exec\"\n\nfunc Spawn() error { return run.Command(\"true\").Run() }\n"
	report, stderr := lintFixture(t, map[string]string{
		"lib/lib.go":                  strings.Replace(spawn, "%s", "lib", 1),
		"cmd/tool/tool.go":            strings.Replace(spawn, "%s", "tool", 1) + "\nfunc Crash() { panic(\"allowed in cmd\") }\n",
		"internal/procenv/command.go": strings.Replace(spawn, "%s", "procenv", 1),
	})
	for _, want := range []string{"lib/lib.go", "cmd/tool/tool.go"} {
		if !strings.Contains(report, want) || !strings.Contains(report, "raw process constructor") {
			t.Errorf("lint did not refuse the aliased constructor in %s:\n%s\nstderr:\n%s", want, report, stderr)
		}
	}
	if strings.Contains(report, "internal/procenv/command.go") || strings.Contains(report, "panic(") {
		t.Errorf("lint refused procenv's own constructor or a panic in cmd:\n%s\nstderr:\n%s", report, stderr)
	}
}

func TestLintRefusesHTTPCallsWithoutATimeLimit(t *testing.T) {
	source := "package %s\n\nimport web \"net/http\"\n\nvar Unlimited = %s\n\nvar Limited = web.Client{Timeout: 1}\n"
	files := map[string]string{}
	for name, use := range map[string]string{
		"client": "web.DefaultClient", "get": "web.Get", "post": "web.Post", "form": "web.PostForm", "head": "web.Head",
	} {
		files["cmd/"+name+"/use.go"] = fmt.Sprintf(source, name, use)
	}
	report, stderr := lintFixture(t, files)
	for path := range files {
		if !strings.Contains(report, path+":5:") {
			t.Errorf("lint did not refuse %s:\n%s\nstderr:\n%s", path, report, stderr)
		}
	}
	if strings.Contains(report, "use.go:7:") || !strings.Contains(report, "http.DefaultClient has no time limit") {
		t.Errorf("lint refused a client with a Timeout or gave no remedy:\n%s\nstderr:\n%s", report, stderr)
	}
}

func lintFixture(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: runs golangci-lint; the fast class runs under -short")
	}
	lint, err := exec.LookPath("golangci-lint")
	if err != nil {
		t.Skip("golangci-lint is not on PATH")
	}
	raw, err := os.ReadFile(filepath.Join(sourceTreeRoot(), ".golangci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := yaml.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	linters := config["linters"].(map[string]any)
	linters["default"], linters["enable"] = "none", []string{"forbidigo"}
	delete(config, "issues")
	delete(config, "formatters")
	body, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeGoFile(t, filepath.Join(dir, "go.mod"), "module fixture\n\ngo 1.26\n")
	writeGoFile(t, filepath.Join(dir, "lint.yml"), string(body))
	for path, src := range files {
		writeGoFile(t, filepath.Join(dir, path), src)
	}
	cmd := exec.Command(lint, "run", "--config", filepath.Join(dir, "lint.yml"), "--allow-parallel-runners", "./...")
	cmd.Dir = dir
	// safety: other fixtures share this module path and file names, so a shared
	// cache can hand back their issues; warnings on stderr can also name paths.
	scratch := t.TempDir()
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-buildvcs=false",
		"GOLANGCI_LINT_CACHE="+filepath.Join(scratch, "lint-cache"), "TMPDIR="+scratch)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, _ := cmd.Output()
	return string(out), stderr.String()
}
