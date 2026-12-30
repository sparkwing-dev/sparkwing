package main

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

var sectionPaths = map[string]string{
	"Top level": "", "`defaults`": "defaults", "Pipeline entry (a `pipelines:` list item)": "pipelines.[]",
	"Repository placement on a pipeline entry": "pipelines.[]",
	"`cancellation`": "pipelines.[].cancellation", "`run`": "pipelines.[].run", "`guards`": "pipelines.[].guards",
	"`placement`": "pipelines.[].placement", "`placement.prefer` list item": "pipelines.[].placement.prefer.[]",
	"`jobs.<job-id>`": "pipelines.[].jobs.*", "Triggers (`on:`)": "pipelines.[].on", "`on.push`": "pipelines.[].on.push",
	"`on.pull_request`": "pipelines.[].on.pull_request", "`on.webhook`": "pipelines.[].on.webhook",
	"`on.schedule`": "pipelines.[].on.schedule.[]", "`on.schedule` list item": "pipelines.[].on.schedule.[]",
	"`sparks` list item": "sparks.[]",
}

var keyRow = regexp.MustCompile("^\\| `([a-z_]+)` \\|")

func documentedKeys(t *testing.T) []string {
	t.Helper()
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "config-reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	path := ""
	for line := range strings.Lines(string(page)) {
		if heading, ok := strings.CutPrefix(strings.TrimSpace(line), "## "); ok {
			if path, ok = sectionPaths[heading]; !ok {
				t.Fatalf("section %q has no path in this test", heading)
			}
		}
		if row := keyRow.FindStringSubmatch(line); row != nil {
			keys = append(keys, strings.TrimPrefix(path+"."+row[1], "."))
		}
	}
	return keys
}

func TestEveryDocumentedKeyIsAcceptedByTheParser(t *testing.T) {
	keys := documentedKeys(t)
	if len(keys) == 0 {
		t.Fatal("the page documents no keys")
	}
	for _, key := range keys {
		parts := strings.Split(key, ".")
		slices.Reverse(parts)
		// safety: the parser checks the key before it refuses the null, so no key needs a valid sample value.
		value := "null"
		for _, part := range parts {
			switch part {
			case "[]":
				value = "[" + value + "]"
			case "*":
				value = "{any: " + value + "}"
			default:
				value = "{" + part + ": " + value + "}"
			}
		}
		_, err := projectconfig.Parse([]byte(value))
		if err == nil || !strings.Contains(err.Error(), "explicit null") {
			t.Errorf("documented key %s: parser says %v", key, err)
		}
	}
}

func TestEveryAcceptedKeyIsDocumented(t *testing.T) {
	documented := documentedKeys(t)
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.Pointer:
			walk(typ.Elem(), path)
		case reflect.Slice:
			walk(typ.Elem(), path+".[]")
		case reflect.Map:
			walk(typ.Elem(), path+".*")
		case reflect.Struct:
			if seen[typ] {
				return
			}
			seen[typ] = true
			for i := range typ.NumField() {
				key, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ",")
				child := strings.TrimPrefix(path+"."+key, ".")
				if !slices.Contains(documented, child) {
					t.Errorf("the parser accepts %s, which the page does not document", child)
				}
				walk(typ.Field(i).Type, child)
			}
		}
	}
	walk(reflect.TypeFor[[]projectconfig.Pipeline](), "pipelines")
	walk(reflect.TypeFor[projectconfig.Config](), "")
}
