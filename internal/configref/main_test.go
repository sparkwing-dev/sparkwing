package main

import (
	"maps"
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
	"`cancellation`": "pipelines.[].cancellation", "`run`": "pipelines.[].run", "`guards`": "pipelines.[].guards",
	"`placement`": "pipelines.[].placement", "`placement.prefer` list item": "pipelines.[].placement.prefer.[]",
	"`jobs.<job-id>`": "pipelines.[].jobs.*", "Triggers (`on:`)": "pipelines.[].on", "`on.push`": "pipelines.[].on.push",
	"`on.pull_request`": "pipelines.[].on.pull_request", "`on.schedule` list item": "pipelines.[].on.schedule.[]",
	"`sparks` list item": "sparks.[]",
}

var keyRow = regexp.MustCompile("^\\| `([^`]+)` \\| `[^`]+` \\| (no|\\*\\*yes\\*\\*) \\|")

func documentedKeys(t *testing.T) (keys, required []string) {
	t.Helper()
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "config-reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	path := ""
	for line := range strings.Lines(string(page)) {
		if heading, ok := strings.CutPrefix(strings.TrimSpace(line), "## "); ok {
			if path, ok = sectionPaths[heading]; !ok {
				t.Fatalf("section %q has no path in this test", heading)
			}
		}
		if row := keyRow.FindStringSubmatch(line); row != nil {
			key := strings.TrimPrefix(path+"."+row[1], ".")
			keys = append(keys, key)
			if row[2] != "no" {
				required = append(required, key)
			}
		}
	}
	return keys, required
}

func TestEveryDocumentedKeyIsAcceptedByTheParser(t *testing.T) {
	keys, _ := documentedKeys(t)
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
	documented, _ := documentedKeys(t)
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

func TestRequiredKeysAreTheOnesTheParserDemands(t *testing.T) {
	const complete = `{pipelines: [{name: demo, entrypoint: Demo, on: {schedule: [{cron: "0 * * * *", where: local}]}, ` +
		`placement: {prefer: [{target: team}]}}], sparks: [{source: example.com/spark, version: v1.0.0}]}`
	for name, config := range map[string]string{
		"only required keys": complete,
		"empty placement":    strings.Replace(complete, "prefer: [{target: team}]", "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := projectconfig.Parse([]byte(config)); err != nil {
				t.Fatal(err)
			}
		})
	}
	entries := map[string]string{
		"pipelines.[].name": "name: demo, ", "pipelines.[].entrypoint": "entrypoint: Demo, ",
		"pipelines.[].on.schedule.[].cron": `cron: "0 * * * *", `, "pipelines.[].on.schedule.[].where": ", where: local",
		"pipelines.[].placement.prefer.[].target": "target: team",
		"sparks.[].source":                        "source: example.com/spark, ", "sparks.[].version": ", version: v1.0.0",
	}
	for key, entry := range entries {
		t.Run("without "+key, func(t *testing.T) {
			field := key[strings.LastIndex(key, ".")+1:]
			_, err := projectconfig.Parse([]byte(strings.Replace(complete, entry, "", 1)))
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Errorf("parser says %v", err)
			}
		})
	}
	_, documented := documentedKeys(t)
	slices.Sort(documented)
	if want := slices.Sorted(maps.Keys(entries)); !slices.Equal(documented, want) {
		t.Errorf("the page marks %v as required, the parser demands %v", documented, want)
	}
}
