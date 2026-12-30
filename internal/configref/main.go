// configref writes docs/config-reference.md to stdout from projectconfig.Config, the type the
// sparkwing.yaml parser decodes into, so the page lists exactly the keys the parser accepts.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

var titles = map[string]string{
	"Config": "Top level", "Defaults": "`defaults`", "Pipeline": "Pipeline entry (a `pipelines:` list item)",
	"Cancellation": "`cancellation`", "RunRestrictions": "`run`", "Guards": "`guards`",
	"Placement": "`placement`", "PlacementTier": "`placement.prefer` list item", "JobOverride": "`jobs.<job-id>`",
	"Events": "Triggers (`on:`)", "PushEvent": "`on.push`", "PullRequestEvent": "`on.pull_request`",
	"Schedule": "`on.schedule` list item", "Spark": "`sparks` list item",
}

var optionalWithoutOmitempty = map[string]bool{"Placement.prefer": true, "Spark.name": true}

var notes = map[string]string{
	"Placement": "See [repository placement](scheduling.md#repository-placement) for targets, holds, default-branch policy and per-job replacement rules.",
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: configref <repo-root>")
		os.Exit(2)
	}
	page, err := render(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "configref:", err)
		os.Exit(2)
	}
	fmt.Print(page)
}

func render(root string) (string, error) {
	docs := map[string]string{}
	for _, dir := range []string{"projectconfig", "pipelines"} {
		if err := fieldDocs(filepath.Join(root, "pkg", dir), docs); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	b.WriteString("<!-- GENERATED from the sparkwing.yaml schema structs (pkg/projectconfig) by internal/configref. Do not edit by hand; regenerate with `bash bin/gen-config-docs.sh`. -->\n")
	b.WriteString("<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->\n")
	b.WriteString("# Config reference\n\n")
	b.WriteString("Every key in `.sparkwing/sparkwing.yaml`, generated from the Go structs the config parser decodes. " +
		"Any other key is refused. `Required` reflects whether the field may be omitted. " +
		"A `sparkwing.yaml` larger than 1 MiB is refused before it is parsed. " +
		"See [machine config](machine-config.md) for controller profiles and [spark libraries](sparks.md) for library configuration.\n\n")
	for _, t := range schemaTypes() {
		if err := section(&b, t, docs); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

func schemaTypes() []reflect.Type {
	var out []reflect.Type
	var visit func(reflect.Type)
	visit = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || t.NumField() == 0 || slices.Contains(out, t) {
			return
		}
		out = append(out, t)
		for i := range t.NumField() {
			visit(t.Field(i).Type)
		}
	}
	visit(reflect.TypeFor[projectconfig.Config]())
	return out
}

func fieldDocs(dir string, docs map[string]string) error {
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			body, ok := spec.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, field := range body.Fields.List {
				for _, name := range field.Names {
					docs[filepath.Base(dir)+"."+spec.Name.Name+"."+name.Name] = field.Doc.Text()
				}
			}
			return false
		})
	}
	return nil
}

func section(b *strings.Builder, t reflect.Type, docs map[string]string) error {
	title := titles[t.Name()]
	if title == "" {
		return fmt.Errorf("config type %s has no section title; add one to titles in internal/configref", t)
	}
	b.WriteString("## " + title + "\n\n")
	b.WriteString("| Field | Type | Required | Description |\n|---|---|---|---|\n")
	for i := range t.NumField() {
		field := t.Field(i)
		key, options, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if key == "-" {
			continue
		}
		doc := docs[t.String()+"."+field.Name]
		if key == "" {
			return fmt.Errorf("config field %s.%s has no yaml key; add one to its yaml tag", t, field.Name)
		}
		if doc == "" {
			return fmt.Errorf("config field %s.%s has no doc comment; add one", t, field.Name)
		}
		required := "**yes**"
		if strings.Contains(options, "omitempty") || optionalWithoutOmitempty[t.Name()+"."+key] {
			required = "no"
		}
		b.WriteString("| `" + key + "` | `" + typeName(field.Type) + "` | " + required + " | " + cell(doc) + " |\n")
	}
	b.WriteString("\n")
	if note := notes[t.Name()]; note != "" {
		b.WriteString(note + "\n\n")
	}
	return nil
}

func typeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return typeName(t.Elem())
	case reflect.Slice:
		return "[]" + typeName(t.Elem())
	case reflect.Map:
		return "map[" + typeName(t.Key()) + "]" + typeName(t.Elem())
	}
	return t.Name()
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	return strings.Join(strings.Fields(s), " ")
}
