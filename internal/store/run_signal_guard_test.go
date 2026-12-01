package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	// safety: a watched table may be named bare, quoted or schema-qualified.
	runStateWriteSQL    = regexp.MustCompile(`(?i)\b(?:INSERT\s+INTO|UPDATE|DELETE\s+FROM)\s+(?:"?\w+"?\.)?(?:"(?:runs|nodes|events)"|(?:runs|nodes|events)\b)`)
	credentialSetSQL    = regexp.MustCompile(`(?is)\bUPDATE\s+(?:"?\w+"?\.)?"?(?:capabilities|sessions)"?\s+SET\b(.*?)(?:\bWHERE\b|$)`)
	endsCredentialSQL   = regexp.MustCompile(`(?i)\b(?:revoked_at|expires_at)\s*=`)
	deleteCredentialSQL = regexp.MustCompile(`(?i)\bDELETE\s+FROM\s+(?:"?\w+"?\.)?"?(?:capabilities|sessions)\b`)
	// safety: a write keyword that ends a literal names its table at run time, which no
	// pattern above can read.
	dynamicWriteSQL = regexp.MustCompile(`(?i)\b(?:INSERT\s+INTO|UPDATE|DELETE\s+FROM)\s*$`)
	// hack: a row lock or an upsert clause also ends in UPDATE without starting a write.
	lockClauseSQL = regexp.MustCompile(`(?i)\b(?:FOR|KEY|DO)\s+UPDATE\s*$`)
	sqlCalls      = map[string]bool{"execContext": true, "queryContext": true, "QueryRowContext": true, "QueryContext": true, "ExecContext": true, "Exec": true, "exec": true, "query": true, "queryRow": true}
	// safety: writers whose table names are built at run time; "marks" requires noteRunChange
	// and "revokes" requires noteRevocation on the writing transaction, and any other value
	// says why no held owner read depends on the tables written.
	dynamicWriters = map[string]string{
		"clampRunLeasesTx":               "marks",
		"(*Operator).relabelPrincipalTx": "marks",
		"deleteTenantRowsTx":             "revokes",
		"clearAdmissionLevelTx":          "writes concurrency holders and waiters only, which no owner read or placement query reads",
		"(*Tenant).admitWorkTx":          "writes concurrency holders and waiters only, which no owner read or placement query reads",
		"renewCapacityTx":                "renews concurrency holder and waiter leases only",
		"(*Tenant).markForDeletionTx":    "writes cron schedules, run effects and local run secrets only; its session deletion marks a revocation",
		"usageStatement":                 "builds usage counter upserts only",
		"(*Tenant).WriteAnnotation":      "writes annotations, which are display text",
		"(*Tenant).WriteSummary":         "writes summaries, which are display text",
	}
	// safety: writers whose run rows no held owner snapshot reads or places by.
	runWriteExemption = map[string]string{
		"(*Operator).backfillClaimSpecTx": "the schema upgrade runs before the store serves, so no owner waits",

		"appendEventTx":                           "inserts an event row only; no owner projection or placement input reads events, and each state change an event records is marked by its own state write",
		"appendStateEventTx":                      "sets the state sequence on an event row only; the state write it records marks the run",
		"(*Tenant).OwnerDebugPause":               "a debug pause's status detail and event are outside the owner projection",
		"(*Tenant).ResumeAuthorizedDebugPause":    "a debug pause's status detail and event are outside the owner projection",
		"(*Tenant).CreateAuthorizedDebugPause":    "a debug pause's status detail and event are outside the owner projection",
		"persistNodeResultSelectorsTx":            "output and manifest records are outside the owner projection and placement",
		"(*Operator).SetNodeAttention":            "attention reasons are diagnostics",
		"retireClaimContextTx":                    "runs inside a job's done edge, which marks the run",
		"(*Tenant).WriteActivity":                 "status detail is display text",
		"renewLauncherPreparationTx":              "lease renewal; a lapsed lease ends the owner's hold by its authority deadline",
		"(*Operator).RecordLauncherSyncFailure":   "the run's display error",
		"(*Operator).deleteRetentionRunsTx":       "deletes only finished runs, which have no owner",
		"addUsageTx":                              "usage counters",
		"(*Tenant).WriteAnnotation":               "annotation counts",
		"insertAdmissionTx":                       "a new run has no owner to wake",
		"(*sealedRotationTx).runEnvironments":     "re-encrypts unchanged values under a new key",
		"(*sealedRotationTx).runArguments":        "re-encrypts unchanged values under a new key",
		"(*sealedRotationTx).expansionArguments":  "re-encrypts unchanged values under a new key",
		"(*Tenant).renewNodeClaimTx":              "lease renewal; a lapsed lease ends the owner's hold by its authority deadline",
		"(*Tenant).renewOwnerTx":                  "lease renewal; a lapsed lease ends the owner's hold by its authority deadline",
		"renewOwnedNodesBillingTx":                "lease renewal; a lapsed lease ends the owner's hold by its authority deadline",
		"(*Tenant).installSubmittedEnvironmentTx": "the submitted environment is outside the projection",
		"(*Operator).claimUnitTx":                 "placement_reason is diagnostic; the claim itself is a job edge, which marks",
	}
	// safety: writers that touch credential lifetimes without ending a live credential.
	revokeExemption = map[string]string{
		"(*Operator).lookupSessionTx":               "extends a live session's expiry and never shortens it",
		"(*Operator).deleteRetentionCapabilitiesTx": "deletes credentials that already expired or were revoked",
		"(*Operator).deleteRetentionIdentityTx":     "deletes sessions that already expired",
	}
	// safety: packages outside the store that may write watched tables directly.
	foreignWriters = map[string]string{
		"internal/store/teststore":    "test fixtures seed rows directly; a held read in a test sees them by its clocks or bound",
		"internal/web/browserfixture": "a browser test fixture revokes sessions in its own throwaway store",
	}
)

func endsCredential(sql string) bool {
	if deleteCredentialSQL.MatchString(sql) {
		return true
	}
	for _, set := range credentialSetSQL.FindAllStringSubmatch(sql, -1) {
		if endsCredentialSQL.MatchString(set[1]) {
			return true
		}
	}
	return false
}

type watchedWrites struct{ run, revocation, dynamic bool }

func (w *watchedWrites) add(sql string) {
	w.run = w.run || runStateWriteSQL.MatchString(sql)
	w.revocation = w.revocation || endsCredential(sql)
}

func literalString(n ast.Node) (string, bool) {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

// hack: SQL kept in a package-level constant or variable counts where a function uses it.
func packageSQL(files []*ast.File) map[string]string {
	sql := map[string]string{}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST && gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				values, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range values.Names {
					if i >= len(values.Values) {
						continue
					}
					var parts []string
					ast.Inspect(values.Values[i], func(n ast.Node) bool {
						if value, ok := literalString(n); ok {
							parts = append(parts, value)
						}
						return true
					})
					sql[name.Name] = strings.Join(parts, " ")
				}
			}
		}
	}
	return sql
}

func parseGoFiles(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	return files
}

// hack: names the variable a method is called on, such as tx in tx.execContext.
func receiverName(call *ast.CallExpr) (string, string, bool) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", "", false
	}
	if ident, ok := selector.X.(*ast.Ident); ok {
		return ident.Name, selector.Sel.Name, true
	}
	return "", selector.Sel.Name, true
}

// hack: reports every function that writes a watched table without marking the transaction
// that ran SQL, beyond the registered dynamic writers and exemptions.
func judgeStoreFunctions(fset *token.FileSet, files []*ast.File, dynamic, runExempt, revokeExempt map[string]string) []string {
	constants := packageSQL(files)
	var findings []string
	seen := map[string]bool{}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var writes watchedWrites
			writers, markers, revokers := map[string]bool{}, map[string]bool{}, map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if value, ok := literalString(n); ok {
						writes.add(value)
						writes.dynamic = writes.dynamic || dynamicWriteSQL.MatchString(value) && !lockClauseSQL.MatchString(value)
					}
				case *ast.Ident:
					if value, ok := constants[n.Name]; ok {
						writes.add(value)
					}
				case *ast.CallExpr:
					receiver, method, ok := receiverName(n)
					if !ok {
						return true
					}
					switch {
					case sqlCalls[method]:
						writers[receiver] = true
					case method == "noteRunChange":
						markers[receiver] = true
					case method == "noteRevocation":
						revokers[receiver] = true
					}
				}
				return true
			})
			key := funcKey(fn)
			where := fset.Position(fn.Pos()).String() + ": " + key
			marks := func(on map[string]bool) bool {
				for receiver := range on {
					if writers[receiver] {
						return true
					}
				}
				return false
			}
			if writes.dynamic {
				seen["dynamic:"+key] = true
				switch reason := dynamic[key]; {
				case reason == "":
					findings = append(findings, where+" builds a write's table name at run time; register it as a dynamic writer")
				case reason == "marks" && !marks(markers):
					findings = append(findings, where+" is a registered dynamic writer without noteRunChange on its transaction")
				case reason == "revokes" && !marks(revokers):
					findings = append(findings, where+" is a registered dynamic writer without noteRevocation on its transaction")
				}
			}
			if writes.run {
				seen["run:"+key] = true
				if !marks(markers) && runExempt[key] == "" && dynamic[key] != "marks" {
					findings = append(findings, where+" writes run state without noteRunChange on its transaction")
				}
			}
			if writes.revocation {
				seen["revoke:"+key] = true
				if !marks(revokers) && revokeExempt[key] == "" {
					findings = append(findings, where+" ends a credential without noteRevocation on its transaction")
				}
			}
		}
	}
	for key := range dynamic {
		if !seen["dynamic:"+key] {
			findings = append(findings, "dynamic writer "+key+" builds no write")
		}
	}
	for key := range runExempt {
		if !seen["run:"+key] {
			findings = append(findings, "run write exemption "+key+" names no writer")
		}
	}
	for key := range revokeExempt {
		if !seen["revoke:"+key] {
			findings = append(findings, "revocation exemption "+key+" names no writer")
		}
	}
	sort.Strings(findings)
	return findings
}

// A held owner snapshot wakes only on writes its transaction marks, so every store function
// that writes run, job or event rows calls noteRunChange on the transaction that ran its SQL,
// and every one that ends a credential calls noteRevocation, unless it is exempt above with
// the reason no owner is waiting on it. A function whose SQL names its table at run time
// must be registered as a dynamic writer. The guard reads SQL literals and package-level
// constants; a mark on the wrong branch of a function that also marks elsewhere is beyond it.
func TestWatchedWritesMarkTheirTransaction(t *testing.T) {
	fset := token.NewFileSet()
	for _, finding := range judgeStoreFunctions(fset, parseGoFiles(t, fset, "."), dynamicWriters, runWriteExemption, revokeExemption) {
		t.Error(finding)
	}
}

func TestOnlyTheStoreWritesWatchedTables(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		if name := entry.Name(); path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") {
			return filepath.SkipDir
		}
		if path == here {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, file := range parseGoFiles(t, fset, path) {
			ast.Inspect(file, func(n ast.Node) bool {
				value, ok := literalString(n)
				if ok && (runStateWriteSQL.MatchString(value) || endsCredential(value)) && foreignWriters[rel] == "" {
					t.Errorf("%s: package %s writes a table held owner reads watch; write it through the store", fset.Position(n.Pos()), rel)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWatchedWriteGuardCatchesUnmarkedWriters(t *testing.T) {
	const src = `package store

const nodesReady = "UPDATE nodes SET ready_at=?"

func unmarkedLiteral(tx *storeTx) { tx.execContext(nil, "UPDATE \"nodes\" SET ready_at=?") }
func unmarkedQualified(tx *storeTx) { tx.execContext(nil, "UPDATE public.runs SET state_seq=?") }
func unmarkedConstant(tx *storeTx) { tx.execContext(nil, nodesReady) }
func unregisteredDynamic(tx *storeTx, table string) { tx.execContext(nil, "UPDATE "+table+" SET lease_expires_at=?") }
func registeredDynamicUnmarked(tx *storeTx, table string) { tx.execContext(nil, "UPDATE "+table+" SET x=?") }
func markedOnAnotherTransaction(tx, other *storeTx) {
	tx.execContext(nil, "UPDATE nodes SET status=?")
	other.noteRunChange("a", "run")
}
func revokedUnmarked(tx *storeTx) { tx.execContext(nil, "UPDATE sessions SET revoked_at=? WHERE hash=?") }
func registeredDynamicUnrevoked(tx *storeTx, table string) { tx.execContext(nil, "DELETE FROM "+table+" WHERE team=?") }
func lockedRead(tx *storeTx) { tx.queryContext(nil, "SELECT id FROM runs WHERE team=? FOR UPDATE") }
func marked(tx *storeTx, table string) {
	tx.noteRunChange("a", "run")
	tx.execContext(nil, "UPDATE nodes SET status=?")
	tx.execContext(nil, "UPDATE "+table+" SET x=?")
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "guard_fixture.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	findings := strings.Join(judgeStoreFunctions(fset, []*ast.File{file}, map[string]string{"registeredDynamicUnmarked": "marks", "registeredDynamicUnrevoked": "revokes", "marked": "marks"}, map[string]string{}, map[string]string{}), "\n")
	for _, name := range []string{"unmarkedLiteral", "unmarkedQualified", "unmarkedConstant", "unregisteredDynamic", "registeredDynamicUnmarked", "markedOnAnotherTransaction", "revokedUnmarked", "registeredDynamicUnrevoked"} {
		if !strings.Contains(findings, ": "+name+" ") {
			t.Errorf("guard missed %s:\n%s", name, findings)
		}
	}
	for _, name := range []string{"marked", "lockedRead"} {
		if strings.Contains(findings, ": "+name+" ") {
			t.Errorf("guard flagged %s:\n%s", name, findings)
		}
	}
}
