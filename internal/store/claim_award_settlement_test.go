package store

import (
	"bytes"
	"encoding/json"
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

	"github.com/sparkwing-dev/sparkwing/internal/nodeproto"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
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
	rotations := 0
	fileset := token.NewFileSet()
	insert := regexp.MustCompile(`(?i)\bINSERT\s+INTO\s+nodes\b`)
	update := regexp.MustCompile(`(?i)\bUPDATE\s+nodes\s+SET\s+`)
	declaration := regexp.MustCompile(`(?i)\b(?:spec_json|spec_hash|compact_exchange_seal)\s*=`)
	runCompactUpdate := regexp.MustCompile(`(?i)\bUPDATE\s+runs\s+SET\s+[^;]*(?:compact_exchange_json|compact_exchange_root)\s*=`)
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
				case *ast.BinaryExpr:
					if n.Op != token.ADD || !update.MatchString(nodeSQLPrefix(n)) {
						break
					}
					if name == "sealed_rotation.go" && fn.Name.Name == "expansionArguments" && nodeRotationSet(n) {
						rotations++
						return false
					}
					t.Errorf("%s concatenates a node update outside the representation-only re-seal", fileset.Position(n.Pos()))
				case *ast.BasicLit:
					if n.Kind != token.STRING {
						break
					}
					sql, err := strconv.Unquote(n.Value)
					if err != nil {
						t.Fatal(err)
					}
					if runCompactUpdate.MatchString(sql) && fn.Name.Name != "writeAcceptedPlanTx" {
						t.Errorf("%s writes compact run content outside plan acceptance", fileset.Position(n.Pos()))
					}
					if insert.MatchString(sql) && fn.Name.Name != "insertNodesTx" {
						t.Errorf("%s writes node declarations outside the acceptance insert", fileset.Position(n.Pos()))
					}
					if tail := update.Split(sql, 2); len(tail) == 2 && (declaration.MatchString(where.Split(tail[1], 2)[0]) || strings.Contains(where.Split(tail[1], 2)[0], "%")) {
						t.Errorf("%s modifies an accepted declaration", fileset.Position(n.Pos()))
					}
				}
				return true
			})
		}
	}
	if rotations != 1 {
		t.Fatalf("found %d representation-only rotation updates, want 1", rotations)
	}
	slices.Sort(callers)
	if want := []string{"insertExpansionTx", "writeAcceptedPlanTx"}; !slices.Equal(callers, want) {
		t.Fatalf("node declaration writers = %v, want %v", callers, want)
	}
}

func nodeSQLPrefix(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			value, _ := strconv.Unquote(expr.Value)
			return value
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return nodeSQLPrefix(expr.X) + nodeSQLPrefix(expr.Y)
		}
	}
	return ""
}

func nodeRotationSet(expr *ast.BinaryExpr) bool {
	column, ok := expr.X.(*ast.BinaryExpr)
	if !ok || column.Op != token.ADD {
		return false
	}
	field, ok := column.Y.(*ast.SelectorExpr)
	if !ok || field.Sel.Name != "name" {
		return false
	}
	ident, ok := field.X.(*ast.Ident)
	return ok && ident.Name == "column" && nodeSQLPrefix(column.X) == "UPDATE nodes SET " &&
		nodeSQLPrefix(expr.Y) == "=? WHERE team=? AND run_id=? AND node_id=?"
}

func TestRotatingNodeArgumentsPreservesTouchedDeclaration(t *testing.T) {
	oldKey, newKey := make([]byte, secrets.KeySize), bytes.Repeat([]byte{2}, secrets.KeySize)
	rotating, err := secrets.NewCipherWithPrevious(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	current, err := secrets.NewCipher(newKey)
	if err != nil {
		t.Fatal(err)
	}
	job := nodewire.JobSpec{ID: "job", Arguments: []nodewire.ArgumentDescription{{Name: "value", Type: "string", Default: new("public-default")}}}
	tenant, request, _ := controllerPlanFixture(t, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{job}}, func(_ *Tenant, request *PlanAcceptance) {
		discovered := job.Arguments[0]
		discovered.JobID = job.ID
		request.Seal.Resolved.ArgumentDeclarations = []nodewire.ArgumentDescription{discovered}
		resolved, resolveErr := nodeproto.ResolveArguments(nodewire.PipelineDescription{Args: request.Seal.Resolved.ArgumentDeclarations, Extra: true}, request.Seal.Request.Request.RequestedArgs)
		if resolveErr != nil {
			t.Fatal(resolveErr)
		}
		request.Seal.Resolved.Args = resolved
	})
	ctx := t.Context()
	ref := runspec.NodeRef{RunID: runspec.RunID(request.RunID), NodeID: "job"}
	readRaw := func() []byte {
		t.Helper()
		var raw []byte
		if err := tenant.s.db.QueryRowContext(ctx, `SELECT spec_json FROM nodes WHERE team=? AND run_id=? AND node_id=?`, tenant.Team(), ref.RunID, ref.NodeID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := readRaw()
	envelope, err := sealedArgumentsEnvelope(before)
	if err != nil || envelope == "" {
		t.Fatalf("old job envelope is missing: %v", err)
	}
	tenant.s.runEnvCipher = rotating
	if err := tenant.s.inTx(ctx, func(tx *storeTx) error {
		return (&sealedRotationTx{tx: tx, cipher: rotating}).expansionArguments(ctx, tenant.Team(), request.RunID)
	}); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(before, readRaw()) {
		t.Fatal("rotation did not rewrite the envelope")
	}
	tenant.s.runEnvCipher = current
	row, err := tenant.ReadNode(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateTouchedScheduleDeclaration(row); err != nil {
		t.Fatal(err)
	}
	var got nodewire.JobSpec
	if err := json.Unmarshal(row.Spec, &got); err != nil || len(got.Arguments) != 1 || got.Arguments[0].Default == nil || *got.Arguments[0].Default != "public-default" {
		t.Fatalf("decoded job changed during rotation: %v", err)
	}
}
