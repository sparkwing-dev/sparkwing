// configref generates docs/config-reference.md from the Go structs
// that define the .sparkwing/sparkwing.yaml schema (pkg/pipelines and
// pkg/projectconfig). The field set, yaml keys, types, and per-field
// godoc are read straight from source, so the config reference is
// derived from the same structs the strict parser enforces and cannot
// claim a field that doesn't exist.
//
// Usage: go run . <repo-root>   (writes markdown to stdout)
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

var fset = token.NewFileSet()

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: configref <repo-root>")
		os.Exit(2)
	}
	root := os.Args[1]
	pf := mustParse(filepath.Join(root, "pkg", "pipelines", "pipelines.go"))
	cf := mustParse(filepath.Join(root, "pkg", "projectconfig", "contract.go"))

	var b strings.Builder
	b.WriteString("<!-- GENERATED from the sparkwing.yaml schema structs (pkg/pipelines, pkg/projectconfig) by internal/configref. Do not edit by hand; regenerate with `bash bin/gen-config-docs.sh`. -->\n")
	b.WriteString("<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->\n")
	b.WriteString("# Config reference\n\n")
	b.WriteString("Reference tables for selected `.sparkwing/sparkwing.yaml` structs, generated from " +
		"the Go structs the config parser enforces. `Required` reflects whether the field may be omitted. " +
		"A `sparkwing.yaml` larger than 1 MiB is refused before it is parsed. " +
		"See [storage backends](backends.md) for profiles and [spark libraries](sparks.md) for library configuration.\n\n")

	section(&b, "Top level", structFields(cf, "Config"))
	section(&b, "`defaults`", structFields(cf, "Defaults"))
	section(&b, "Pipeline entry (a `pipelines:` list item)", structFields(pf, "Pipeline"))
	section(&b, "`cancellation`", structFields(mustParse(filepath.Join(root, "pkg", "pipelines", "cancellation.go")), "Cancellation"))
	var placementFields []fieldDoc
	for _, field := range structFields(cf, "Pipeline") {
		if field.yaml == "placement" || field.yaml == "jobs" {
			placementFields = append(placementFields, field)
		}
	}
	section(&b, "Repository placement on a pipeline entry", placementFields)
	b.WriteString("See [repository placement](scheduling.md#repository-placement) for targets, holds, default-branch policy and per-job replacement rules.\n\n")
	section(&b, "`placement`", structFields(cf, "Placement"))
	section(&b, "`placement.prefer` list item", structFields(cf, "PlacementTier"))
	section(&b, "`jobs.<job-id>`", structFields(cf, "JobOverride"))
	section(&b, "`guards`", structFields(pf, "Guards"))
	section(&b, "Triggers (`on:`)", structFields(pf, "Triggers"))
	section(&b, "`on.push`", structFields(pf, "PushTrigger"))
	section(&b, "`on.pull_request`", structFields(pf, "PullRequestTrigger"))
	section(&b, "`on.schedule`", structFields(pf, "ScheduleTrigger"))
	section(&b, "`on.webhook`", structFields(pf, "WebhookTrigger"))

	fmt.Print(b.String())
}

func mustParse(path string) *ast.File {
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		fmt.Fprintln(os.Stderr, "configref parse:", err)
		os.Exit(2)
	}
	return f
}

type fieldDoc struct {
	yaml     string
	typ      string
	doc      string
	required bool
}

func structFields(f *ast.File, name string) []fieldDoc {
	var out []fieldDoc
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != name {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return true
		}
		for _, fld := range st.Fields.List {
			if fld.Tag == nil || len(fld.Names) == 0 {
				continue
			}
			tag := reflect.StructTag(strings.Trim(fld.Tag.Value, "`"))
			yt := tag.Get("yaml")
			if yt == "" || yt == "-" {
				continue
			}
			parts := strings.Split(yt, ",")
			doc := fld.Doc.Text()
			if doc == "" && fld.Comment != nil {
				doc = fld.Comment.Text()
			}
			out = append(out, fieldDoc{
				yaml:     parts[0],
				typ:      typeString(fld.Type),
				doc:      doc,
				required: !slices.Contains(parts[1:], "omitempty"),
			})
		}
		return false
	})
	return out
}

func typeString(e ast.Expr) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, e)
	return strings.TrimPrefix(b.String(), "*")
}

func section(b *strings.Builder, title string, fields []fieldDoc) {
	if len(fields) == 0 {
		return
	}
	b.WriteString("## " + title + "\n\n")
	b.WriteString("| Field | Type | Required | Description |\n|---|---|---|---|\n")
	for _, f := range fields {
		req := "no"
		if f.required {
			req = "**yes**"
		}
		b.WriteString("| `" + f.yaml + "` | `" + f.typ + "` | " + req + " | " + cell(f.doc) + " |\n")
	}
	b.WriteString("\n")
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", "\\|")
	return strings.Join(strings.Fields(s), " ")
}
