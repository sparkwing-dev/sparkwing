package testenv_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type toolSkip struct {
	function string
	line     int
}

// missingToolSkips finds each if statement that tests an exec.LookPath error
// and skips the test in one of its branches.
func missingToolSkips(source string) ([]toolSkip, error) {
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, "fixture.go", source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	aliases := map[string]bool{}
	for _, imp := range file.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path != "os/exec" {
			continue
		}
		alias := "exec"
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		aliases[alias] = true
	}
	var found []toolSkip
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		// safety: ast.Inspect visits in source order, so this holds whether the
		// latest assignment to each name came from a lookup.
		fromLookup := map[string]bool{}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				recordLookup(fromLookup, aliases, node)
			case *ast.IfStmt:
				if init, ok := node.Init.(*ast.AssignStmt); ok {
					recordLookup(fromLookup, aliases, init)
				}
				if !names(node.Cond, fromLookup) {
					return true
				}
				for _, line := range skipLines(positions, node) {
					skip := toolSkip{function.Name.Name, line}
					if !slices.Contains(found, skip) {
						found = append(found, skip)
					}
				}
			}
			return true
		})
	}
	return found, nil
}

// recordLookup notes whether the last name an assignment sets, where Go code
// puts the error, came from exec.LookPath.
func recordLookup(fromLookup, aliases map[string]bool, assignment *ast.AssignStmt) {
	name, ok := assignment.Lhs[len(assignment.Lhs)-1].(*ast.Ident)
	if !ok {
		return
	}
	call, ok := assignment.Rhs[len(assignment.Rhs)-1].(*ast.CallExpr)
	if !ok {
		fromLookup[name.Name] = false
		return
	}
	switch function := call.Fun.(type) {
	case *ast.SelectorExpr:
		owner, ok := function.X.(*ast.Ident)
		fromLookup[name.Name] = ok && aliases[owner.Name] && function.Sel.Name == "LookPath"
	case *ast.Ident:
		fromLookup[name.Name] = aliases["."] && function.Name == "LookPath"
	default:
		fromLookup[name.Name] = false
	}
}

func names(condition ast.Expr, fromLookup map[string]bool) bool {
	found := false
	ast.Inspect(condition, func(node ast.Node) bool {
		name, ok := node.(*ast.Ident)
		found = found || ok && fromLookup[name.Name]
		return !found
	})
	return found
}

func skipLines(positions *token.FileSet, branch *ast.IfStmt) []int {
	var lines []int
	ast.Inspect(branch, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if method, ok := call.Fun.(*ast.SelectorExpr); ok {
			switch method.Sel.Name {
			case "Skip", "Skipf", "SkipNow":
				lines = append(lines, positions.Position(call.Pos()).Line)
			}
		}
		return true
	})
	return lines
}

func TestGuardFindsMissingToolSkips(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want int
	}{
		{"error from an assignment", `import "os/exec"; func f(){_, err := exec.LookPath("jq"); if err != nil {t.Skip("no jq")}}`, 1},
		{"error from the if statement", `import "os/exec"; func f(){if _, err := exec.LookPath("jq"); err != nil {t.Skipf("no %s", "jq")}}`, 1},
		{"skip in the else branch", `import "os/exec"; func f(){if _, err := exec.LookPath("jq"); err == nil {run()} else {t.SkipNow()}}`, 1},
		{"skip in a subtest", `import "os/exec"; func f(){t.Run("a", func(t *testing.T){_, err := exec.LookPath("jq"); if err != nil {t.Skip()}})}`, 1},
		{"renamed import", `import run "os/exec"; func f(){_, err := run.LookPath("jq"); if err != nil {t.Skip()}}`, 1},
		{"dot import", `import . "os/exec"; func f(){_, err := LookPath("jq"); if err != nil {t.Skip()}}`, 1},
		{"nested condition", `import "os/exec"; func f(){_, err := exec.LookPath("jq"); if err != nil {if err != nil {t.Skip()}}}`, 1},
		{"failure instead of a skip", `import "os/exec"; func f(){_, err := exec.LookPath("jq"); if err != nil {t.Fatal(err)}}`, 0},
		{"testenv decides", `import "os/exec"; func f(){_, err := exec.LookPath("jq"); if err != nil {testenv.Unavailable(t, err)}}`, 0},
		{"error reassigned before the skip", `import "os/exec"; func f(){_, err := exec.LookPath("jq"); must(err); err = connect(); if err != nil {t.Skip()}}`, 0},
		{"skip on another condition", `import "os/exec"; func f(){_, err := exec.LookPath("jq"); must(err); if testing.Short() {t.Skip()}}`, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			skips, err := missingToolSkips("package fixture;" + test.body)
			if err != nil || len(skips) != test.want {
				t.Fatalf("skips = %v, %v; want %d", skips, err, test.want)
			}
		})
	}
}

//sparkwing:critical
func TestMissingToolSkipsGoThroughTestenv(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		// safety: the SDK module cannot import the host module's testenv.
		"sparkwing/tidy_closure_test.go TestSDKTidyClosureNeedsOnlySmallModules":         true,
		"sparkwing/tidy_closure_test.go TestSDKCompileClosureSkipsHeavyStandardPackages": true,
		// safety: this test covers the path without docker, so a missing docker leaves no container test unrun.
		"internal/hosthelpers/services/services_test.go TestWithServices_DockerMissing": true,
	}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "node_modules", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		skips, err := missingToolSkips(string(source))
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		for _, skip := range skips {
			site := relative + " " + skip.function
			if _, ok := allowed[site]; ok {
				allowed[site] = false
				continue
			}
			t.Errorf("%s:%d: %s skips when a tool is missing, which reports a pass; use testenv.Tool or testenv.Unavailable", relative, skip.line, skip.function)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for site, unused := range allowed {
		if unused {
			t.Errorf("%s no longer skips for a missing tool; remove it from the allowed sites", site)
		}
	}
}
