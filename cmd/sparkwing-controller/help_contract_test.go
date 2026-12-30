package main

import (
	"io"
	"strings"
	"testing"

	flag "github.com/spf13/pflag"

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
	fs := flag.NewFlagSet("sparkwing-controller", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := runWithFlagSet(fs, []string{"--help"}); err != nil {
		t.Fatal(err)
	}
	fs.VisitAll(func(registered *flag.Flag) {
		name, help := registered.Name, strings.TrimSpace(registered.Usage)
		if help == "" || strings.EqualFold(strings.TrimSuffix(help, "."), strings.ReplaceAll(name, "-", " ")) {
			t.Errorf("--%s has no help text of its own (%q)", name, registered.Usage)
		}
		listed, ok := registry[name]
		if !ok {
			t.Errorf("--%s is missing from the registry", name)
		} else if (registered.Value.Type() != "bool") != (listed.Argument != "") {
			t.Errorf("--%s argument differs between registry and parser", name)
		}
		delete(registry, name)
	})
	for name := range registry {
		t.Errorf("registry advertises unparsed --%s", name)
	}
}
