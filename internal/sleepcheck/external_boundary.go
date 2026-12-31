package main

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/gatescope"
)

type externalBoundary struct {
	file     string
	function string
	duration string
	marker   string
}

type sourcePosition struct {
	line   int
	column int
}

var approvedExternalBoundaries = []externalBoundary{
	{
		file: "bin/desktop_update_systemd_test.go", function: "TestDesktopUpdaterSystemdLifetimeAndControllerKeys",
		duration: "20 * time.Millisecond",
		marker:   "// sleepcheck:external-boundary await the fixture build child in the real user unit",
	},
	{
		file: "bin/desktop_update_e2e_test.go", function: "TestDesktopUpdaterRealIntakeRaceAndRollback",
		duration: "25 * time.Millisecond",
		marker:   "// sleepcheck:external-boundary coordinate updater and CLI subprocess markers",
	},
	{
		file: "bin/desktop_update_e2e_test.go", function: "TestDesktopUpdaterRealIntakeRaceAndRollback",
		duration: "15 * time.Second",
		marker:   "// sleepcheck:external-boundary join the private controller before replacing it",
	},
	{
		file: "bin/desktop_update_e2e_test.go", function: "TestDesktopUpdaterRealIntakeRaceAndRollback",
		duration: "20 * time.Second",
		marker:   "// sleepcheck:external-boundary a real controller outage must outlast the old 700ms intake budget",
	},
	{
		file: "tests/acceptance/artifacts_cli_e2e_test.go", function: "TestArtifactsCLIRealMembersAndInterrupt",
		duration: "10 * time.Second",
		marker:   "// sleepcheck:external-boundary SIGINT must unwind the real streaming CLI process",
	},
	{
		file: ".sparkwing/jobs/release_cli_e2e_test.go", function: "TestReleaseCLIWithConcurrentMainActor",
		duration: "20 * time.Millisecond",
		marker:   "// sleepcheck:external-boundary wait for the real Git publication subprocess",
	},
	{
		file: "internal/nodehost/host_exec_windows_test.go", function: "TestWindowsHostCommandKeepsBufferedOutputPastSlowSink",
		duration: "2 * commandDrainGrace",
		marker:   "// sleepcheck:external-boundary real OS pipe deadline; synctest cannot model the sink mutex",
	},
	{
		file: "tests/acceptance/local_features_e2e_linux_test.go", function: "await",
		duration: "25 * time.Millisecond",
		marker:   "// sleepcheck:external-boundary real CLI processes and filesystem markers need a paced poll",
	},
	{
		file: "tests/acceptance/feature_e2e_test.go", function: "newFeatureController",
		duration: "10 * time.Second",
		marker:   "// sleepcheck:external-boundary a controller subprocess must exit before its private state is removed",
	},
	{
		file: "tests/acceptance/feature_e2e_test.go", function: "await",
		duration: "100 * time.Millisecond",
		marker:   "// sleepcheck:external-boundary real controller processes and HTTP state need a paced poll",
	},
	{
		file: "tests/acceptance/feature_scenarios_e2e_test.go", function: "delay",
		duration: "duration",
		marker:   "// sleepcheck:external-boundary placement holds and recovery sweeps run on the external controller's real clock",
	},
	{
		file: "internal/nodehost/host_exec_stdin_unix_test.go", function: "TestHostCommandKeepsBufferedOutputPastASlowSink",
		duration: "2 * commandDrainGrace",
		marker:   "// sleepcheck:external-boundary real OS pipe deadline; synctest cannot model the sink mutex",
	},
	{
		file: "internal/controller/direct_source_e2e_test.go", function: "awaitSuccess",
		duration: "500 * time.Millisecond",
		marker:   "// sleepcheck:external-boundary external runner status needs a paced HTTP poll",
	},
	{
		file: "cmd/sparkwing/local_runner_poll_unix_test.go", function: "pollLocalRunner",
		duration: "20 * time.Millisecond",
		marker:   "// sleepcheck:external-boundary real runner processes, services and socket state need a paced poll",
	},
}

func approvedWaits(root string, rules []externalBoundary) (map[string]map[sourcePosition]bool, []externalBoundary) {
	allowed := map[string]map[sourcePosition]bool{}
	var stale []externalBoundary
	for _, rule := range rules {
		path := filepath.Join(root, filepath.FromSlash(rule.file))
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			stale = append(stale, rule)
			continue
		}
		timePkg, dot := importAlias(file, "time")
		if dot != nil || timePkg == "" {
			stale = append(stale, rule)
			continue
		}
		var matched []sourcePosition
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != rule.function || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				clause, ok := node.(*ast.CommClause)
				if !ok {
					return true
				}
				statement, ok := clause.Comm.(*ast.ExprStmt)
				if !ok {
					return true
				}
				receive, ok := statement.X.(*ast.UnaryExpr)
				if !ok || receive.Op != token.ARROW {
					return true
				}
				call, ok := receive.X.(*ast.CallExpr)
				if !ok {
					return true
				}
				name, ok := pkgCall(call.Fun, timePkg)
				if !ok || name != "After" || len(call.Args) != 1 || normalizedDuration(fset, call.Args[0]) != rule.duration {
					return true
				}
				position := fset.Position(call.Pos())
				for _, group := range file.Comments {
					if len(group.List) == 1 && group.List[0].Text == rule.marker && fset.Position(group.End()).Line == position.Line-1 {
						matched = append(matched, sourcePosition{position.Line, position.Column})
					}
				}
				return true
			})
		}
		if len(matched) != 1 {
			stale = append(stale, rule)
			continue
		}
		if allowed[rule.file] == nil {
			allowed[rule.file] = map[sourcePosition]bool{}
		}
		allowed[rule.file][matched[0]] = true
	}
	return allowed, stale
}

func normalizedDuration(fset *token.FileSet, expr ast.Expr) string {
	var text bytes.Buffer
	if err := format.Node(&text, fset, expr); err != nil {
		return ""
	}
	return text.String()
}

func withoutApproved(findings []finding, allowed map[string]map[sourcePosition]bool) []finding {
	var out []finding
	for _, f := range findings {
		if !allowed[f.file][sourcePosition{f.line, f.column}] {
			out = append(out, f)
		}
	}
	return out
}

func unconsumedBoundaryMarkers(root string, allowed map[string]map[sourcePosition]bool) ([]finding, error) {
	return unconsumedBoundaryMarkersWithWalk(root, allowed, gatescope.Walk)
}

func unconsumedBoundaryMarkersWithWalk(root string, allowed map[string]map[sourcePosition]bool, walk func(string, string, func(string, string)) error) ([]finding, error) {
	var unused []finding
	err := walk(root, "_test.go", func(path, rel string) {
		// perf: every source is read, but only possible markers need a comment-aware AST.
		source, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(source, []byte("sleepcheck:external-boundary")) {
			return
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, source, parser.ParseComments)
		if err != nil {
			return
		}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if !strings.HasPrefix(comment.Text, "// sleepcheck:external-boundary") {
					continue
				}
				line := fset.Position(comment.Pos()).Line
				consumed := false
				for position := range allowed[rel] {
					if position.line == line+1 {
						consumed = true
					}
				}
				if !consumed {
					unused = append(unused, finding{file: rel, line: line, form: "unapproved external-boundary marker"})
				}
			}
		}
	})
	return unused, err
}
