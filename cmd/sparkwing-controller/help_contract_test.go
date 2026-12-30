package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
)

func TestControllerDescribesEveryRegisteredFlag(t *testing.T) {
	registry := map[string]clisurface.Flag{}
	for _, command := range clisurface.Registry() {
		if command.Path == "sparkwing-controller" {
			for _, listed := range command.Flags {
				registry[listed.Name] = listed
			}
		}
	}
	output, err := os.CreateTemp(t.TempDir(), "help")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	stderr := os.Stderr
	os.Stderr = output
	defer func() { os.Stderr = stderr }()
	if err := run([]string{"--help"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range regexp.MustCompile(`(?m)^ +(?:-[a-zA-Z], )?--([a-z][a-z0-9-]*)(?:\[=[^\]]*\])?(?: (string|int|duration))?(?: +(.*))?$`).FindAllStringSubmatch(string(raw), -1) {
		name, help := line[1], strings.TrimSpace(line[3])
		if help == "" || strings.HasPrefix(help, "(default ") || strings.EqualFold(strings.TrimSuffix(help, "."), strings.ReplaceAll(name, "-", " ")) {
			t.Errorf("--%s has no help text of its own (%q)", name, line[0])
		}
		listed, ok := registry[name]
		if !ok {
			t.Errorf("--%s is missing from the registry", name)
		} else if (line[2] != "") != (listed.Argument != "") {
			t.Errorf("--%s argument differs between registry and parser", name)
		}
		delete(registry, name)
	}
	for name := range registry {
		t.Errorf("registry advertises unparsed --%s", name)
	}
}
