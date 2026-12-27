package apierrhttp_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	errorText = regexp.MustCompile(`\.Error\(\)|[SF]print\w*\([^;]*\berr\b`)
	// safety: a status or code that is absent here, or held in a variable, may be a 5xx.
	safeStatus       = regexp.MustCompile(`\b(StatusOK|(Status)?(BadRequest|Forbidden|NotFound|Conflict)|Unauthenticated|RateLimited)\b`)
	fixturesAndOwner = regexp.MustCompile(`/(testdata|apierrhttp|browserfixture|githubtest|googletest|jwkstest)/`)
)

// safety: each of these sends error text on purpose, to the reader named here.
var errorTextReaders = map[string]string{
	"cluster/runWithMetrics":        "monitoring: docs/self-hosting.md promises the claim error in the runner's /healthz body",
	"wingd/admissionHTTPFailure":    "a verified same-user socket peer: the operator's own CLI",
	"wingd/controllerHTTP":          "a verified same-user socket peer: the operator's own CLI",
	"wingd/serveProfile":            "a verified same-user socket peer: the operator's own CLI",
	"wingd/writeLocalRunnerFailure": "a verified same-user socket peer: the operator's own CLI and runner",
}

// safety: a handler answers a server fault through WriteError or a policy error, never with an error's own text. The check reads
// one function at a time, so text that another function returns or formats passes it.
func TestHandlersKeepErrorTextOutOfServerFaults(t *testing.T) {
	handlers, unused := 0, make(map[string]bool)
	for name := range errorTextReaders {
		unused[name] = true
	}
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || fixturesAndOwner.MatchString(path) {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files := token.NewFileSet()
		source, err := parser.ParseFile(files, path, content, 0)
		if err != nil {
			return err
		}
		text := func(node ast.Node) string {
			return string(content[files.Position(node.Pos()).Offset:files.Position(node.End()).Offset])
		}
		for _, declaration := range source.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !strings.Contains(text(fn), "http.ResponseWriter") {
				continue
			}
			handlers++
			name := filepath.Base(filepath.Dir(path)) + "/" + fn.Name.Name
			for _, position := range errorTextAnswers(fn, text) {
				delete(unused, name)
				if errorTextReaders[name] == "" {
					t.Errorf("%s: %s may send an error's text in a 5xx body; answer with apierrhttp.WriteError, which logs it", files.Position(position), name)
				}
			}
		}
		return nil
	})
	if err != nil || handlers == 0 || len(unused) != 0 {
		t.Fatalf("read %d handlers (%v); errorTextReaders names functions that send no error text: %v", handlers, err, unused)
	}
}

func errorTextAnswers(fn *ast.FuncDecl, text func(ast.Node) string) []token.Pos {
	var found []token.Pos
	holds := errorText
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			if value := text(node.Rhs[0]); holds.MatchString(value) && !safeStatus.MatchString(value) {
				holds = regexp.MustCompile(holds.String() + `|\b` + regexp.QuoteMeta(text(node.Lhs[0])) + `\b`)
			}
		case *ast.CallExpr:
			if call := text(node); len(node.Args) > 1 && text(node.Args[0]) == "w" && holds.MatchString(call) && !safeStatus.MatchString(call) {
				found = append(found, node.Pos())
			}
		}
		return true
	})
	return found
}
