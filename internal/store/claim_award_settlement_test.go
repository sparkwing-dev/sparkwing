package store

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestIdleAwardGraphHasNoSchedulingDecisions(t *testing.T) {
	random := rand.New(rand.NewPCG(312, 982))
	for range 1000 {
		graph := ScheduleSnapshot{DryRun: random.IntN(2) == 1, SelectionSkips: map[string]string{}}
		for index := range 1 + random.IntN(40) {
			node := ScheduleNode{ID: fmt.Sprintf("job-%d", index), Kind: "work"}
			if index != 0 {
				node.Deps = []string{graph.Nodes[random.IntN(index)].ID}
			}
			switch random.IntN(4) {
			case 0:
				node.Status, node.Claimed = "pending", true
			case 1:
				node.Status, node.Ready = "pending", true
			case 2:
				node.Status, node.Claimed = "running", true
			default:
				node.Status, node.Outcome = "done", []string{"success", "failed", "skipped", "cancelled", "memoized"}[random.IntN(5)]
			}
			if random.IntN(2) == 0 {
				graph.SelectionSkips[node.ID] = "not selected"
			}
			graph.Nodes = append(graph.Nodes, node)
		}
		graph.Nodes[0].Status, graph.Nodes[0].Outcome = "pending", ""
		graph.Nodes[0].Claimed, graph.Nodes[0].Ready = true, false
		if got := Decide(graph); len(got.Nodes) != 0 || got.Outcome != "" {
			t.Fatalf("idle graph with an active award produced %+v", got)
		}
	}
}

func TestNodeDeclarationWritesUseAcceptanceTransactions(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var callers []string
	fileset := token.NewFileSet()
	insert := regexp.MustCompile(`(?i)\bINSERT\s+INTO\s+nodes\b`)
	update := regexp.MustCompile(`(?i)\bUPDATE\s+nodes\s+SET\s+`)
	declaration := regexp.MustCompile(`(?i)\b(?:spec_json|spec_hash)\s*=`)
	where := regexp.MustCompile(`(?i)\bWHERE\b`)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if ident, ok := n.Fun.(*ast.Ident); ok && ident.Name == "insertNodesTx" {
						callers = append(callers, fn.Name.Name)
					}
				case *ast.BasicLit:
					if n.Kind != token.STRING {
						break
					}
					sql, err := strconv.Unquote(n.Value)
					if err != nil {
						t.Fatal(err)
					}
					if insert.MatchString(sql) && fn.Name.Name != "insertNodesTx" {
						t.Errorf("%s writes node declarations outside the acceptance insert", fileset.Position(n.Pos()))
					}
					if tail := update.Split(sql, 2); len(tail) == 2 && declaration.MatchString(where.Split(tail[1], 2)[0]) {
						t.Errorf("%s modifies an accepted declaration", fileset.Position(n.Pos()))
					}
				}
				return true
			})
		}
	}
	slices.Sort(callers)
	if want := []string{"insertExpansionTx", "writeAcceptedPlanTx"}; !slices.Equal(callers, want) {
		t.Fatalf("node declaration writers = %v, want %v", callers, want)
	}
}
