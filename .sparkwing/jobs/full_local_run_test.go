package jobs

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestFullLocalRunTestsEveryGateModule(t *testing.T) {
	root := sourceTreeRoot()
	if root == "" {
		t.Fatal("could not locate the repository root from this file's compile-time path")
	}
	t.Chdir(root)
	modules, err := committedModuleDirs(newTestContext(t))
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(root, "DELIVERY.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(body), "\n### Full local test run\n")
	if !found {
		t.Fatal("DELIVERY.md has no Full local test run section")
	}
	section, _, _ = strings.Cut(section, "\n### ")
	for _, module := range modules {
		target := ""
		if module != "." {
			target = `-C ` + regexp.QuoteMeta(module) + ` `
		}
		command := regexp.MustCompile(`(?m)^(?:GOWORK=off )?go ` + target + `test -timeout ` + productGoTestTimeout + ` \./\.\.\.$`)
		if !command.MatchString(section) {
			t.Errorf("the gate tests module %s, but the Full local test run section in DELIVERY.md has no line matching %s", module, command)
		}
	}
}
