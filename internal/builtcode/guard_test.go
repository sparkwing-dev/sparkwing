package builtcode

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	goName     = regexp.MustCompile(`code-[0-9a-f]{8,}|^code-$|^code-%`)
	scriptName = regexp.MustCompile("code-[0-9a-f]{8,}|[\"'`]code-(%|[\"'`])|`code-\\$\\{")
)

func namesMadeOutside(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		name := entry.Name()
		if entry.IsDir() {
			if rel == "internal/builtcode" || slices.Contains([]string{".git", "node_modules", "testdata", "dist", ".next", "next-out"}, name) {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(name, "_test.go") || strings.Contains(name, ".test."):
		case strings.HasSuffix(name, ".go"):
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.BasicLit:
					if value, err := strconv.Unquote(node.Value); node.Kind == token.STRING && err == nil && goName.MatchString(value) {
						found = append(found, rel+": string "+node.Value)
					}
				case *ast.CompositeLit:
					if selector, ok := node.Type.(*ast.SelectorExpr); ok && selector.Sel.Name == "CodeName" {
						found = append(found, rel+": builds runspec.CodeName")
					}
				}
				return true
			})
		case slices.Contains([]string{".ts", ".tsx", ".js", ".mjs", ".cjs"}, filepath.Ext(name)):
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if match := scriptName.Find(body); match != nil {
				found = append(found, rel+": "+string(match))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestOnlyBuiltcodeMakesNames(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range namesMadeOutside(t, root) {
		t.Errorf("only internal/builtcode may make a code name: %s", finding)
	}
}

func TestNameGuardCatchesOutsideMakers(t *testing.T) {
	root := t.TempDir()
	for path, body := range map[string]string{
		"a/prefix.go":             "package a\n\nfunc f(sum string) string { return \"code-\" + sum }\n",
		"a/literal.go":            "package a\n\nconst n = \"code-0123456789abcdef\"\n",
		"a/built.go":              "package a\n\nvar v = runspec.CodeName{}\n",
		"a/aliased.go":            "package a\n\nvar w = rs.CodeName{}\n",
		"a/template.ts":           "export const n = (sum: string) => `code-${sum}`;\n",
		"a/quoted.mjs":            "export const n = 'code-' + sum;\n",
		"a/format.go":             "package a\n\nconst f = \"code-%x\"\n",
		"a/format.cjs":            "module.exports = util.format('code-%s', sum);\n",
		"a/view.tsx":              "export const n = 'code-' + sum;\n",
		"a/plain.js":              "exports.n = 'code-' + sum;\n",
		"a/allowed.go":            "package a\n\nconst n = \"code-block\"\n",
		"internal/builtcode/b.go": "package builtcode\n\nconst p = \"code-\"\n",
	} {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var files []string
	for _, finding := range namesMadeOutside(t, root) {
		file, _, _ := strings.Cut(finding, ":")
		files = append(files, file)
	}
	slices.Sort(files)
	if want := []string{"a/aliased.go", "a/built.go", "a/format.cjs", "a/format.go", "a/literal.go", "a/plain.js", "a/prefix.go", "a/quoted.mjs", "a/template.ts", "a/view.tsx"}; !slices.Equal(files, want) {
		t.Fatalf("caught %v, want %v", files, want)
	}
}
