package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/gatescope"
)

var bannedCalls = map[string]bool{
	"Sleep":     true,
	"After":     true,
	"Tick":      true,
	"NewTimer":  true,
	"NewTicker": true,
}

var clockReads = map[string]bool{
	"Now":   true,
	"Since": true,
	"Until": true,
}

type finding struct {
	file   string
	line   int
	column int
	form   string
	read   bool
}

type unreadable struct {
	file string
	err  error
}

const systemClock = " reads the system clock"

const systemClockMarker = "// sleepcheck:system-clock"

const markerUnused = "a system-clock marker needs a reason and a clock read on the next line"

const unjudgeable = "cannot judge this file; import time by name"

const usageText = `usage: sleepcheck [-staged | -base ref] [-allow-no-diff] [-tracked] <root>

<root> is one directory to walk, normally the repository root; sleepcheck
takes no list of files. It walks every _test.go file under <root> and skips
vendor, testdata, node_modules, .git and .claude-scratch.
Scoped runs parse only touched tests for ordinary waits; approved boundaries
and external-boundary markers are still audited across the entire tree.

Banned in a test: time.Sleep, time.After, time.Tick, time.NewTimer and
time.NewTicker, and time.Now, time.Since and time.Until, each whether called
or taken as a value. Inside the function a test passes to synctest.Test the
clock is fake and all of these are allowed. A function that takes a *testing.B
may read the clock to measure. A file that dot-imports time cannot be judged
and fails for that reason.

A test that needs the real clock may read it on the line below a comment
"// sleepcheck:system-clock <reason>". A marker without a reason or without a
read below it fails the run. It does not permit a wait or a sleep.

Approved real HTTP/process bounds require an exact source marker,
file, function and duration; a stale or changed exception fails the run.

-staged and -base narrow the report to the lines those diffs add, which is how
a test written before this rule keeps passing; -base also reads untracked
_test.go files, which git diff alone leaves out. A run with neither judges
every test file in the tree. A _test.go file the parser rejects fails the run
when the scope names it, because a file the gate could not read is a file it
did not judge.

flags:
`

const advice = `A test that waits on the wall clock passes on an idle box and fails on a loaded
one. Instead of sleeping or reading the clock:
  - wait on the channel, condition, or state the code under test signals
  - inject a clock the test controls, or a fake the code under test accepts
  - use testing/synctest, whose clock advances once every goroutine is blocked
A test that needs the real clock may read it on the line below a comment
"// sleepcheck:system-clock <reason>".
`

const alternatives = "wait on a signaled condition, inject a fake clock, or use testing/synctest"

const readAlternatives = "use a fixed instant such as time.Date(...), the clock of the store or server under test, or testing/synctest"

func usage() {
	fmt.Fprint(flag.CommandLine.Output(), usageText)
	flag.PrintDefaults()
}

func main() {
	tracked := flag.Bool("tracked", false, "only read tracked source files")
	staged := flag.Bool("staged", false, "only report waits in the staged diff (the pre-commit gate)")
	base := flag.String("base", "", "only report waits added vs the fork point from this git ref")
	allowNoDiff := flag.Bool("allow-no-diff", false, "pass instead of failing when the diff cannot be computed; the run gates nothing")
	flag.Usage = usage
	flag.Parse()
	if flag.NArg() != 1 {
		usage()
		os.Exit(2)
	}
	root := flag.Arg(0)
	var added map[string]map[int]bool
	if *staged || *base != "" {
		var aerr error
		if *tracked {
			added, aerr = gatescope.TrackedAddedLines(root, *staged, *base, "*_test.go")
		} else {
			added, aerr = scopedAdds(root, *staged, *base)
		}
		if aerr != nil {
			if !*allowNoDiff {
				fmt.Fprintln(os.Stderr, diffFailure(*base, aerr))
				os.Exit(2)
			}
			fmt.Fprintf(os.Stderr, "sleepcheck: cannot compute the diff (%v); -allow-no-diff accepted a run that gates nothing\n", aerr)
			fmt.Println("sleepcheck: skipped (no diff)")
			return
		}
	}

	walk := gatescope.Walk
	if *tracked {
		walk = gatescope.WalkTracked
	}
	findings, unread, err := scanWithWalk(root, added, walk)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sleepcheck:", err)
		os.Exit(2)
	}
	allowed, stale := approvedWaits(root, approvedExternalBoundaries)
	findings = withoutApproved(findings, allowed)
	unusedMarkers, err := unconsumedBoundaryMarkersWithWalk(root, allowed, walk)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sleepcheck:", err)
		os.Exit(2)
	}

	if *staged || *base != "" {
		findings = onlyAdded(findings, added)
		unread = onlyChanged(unread, root, added)
	}

	if len(findings) > 0 {
		report(findings)
	}
	if len(unread) > 0 {
		fmt.Print(unreadableFailure(unread))
	}
	for _, rule := range stale {
		fmt.Printf("%s: approved external-boundary wait missing or changed in %s (%s)\n",
			rule.file, rule.function, rule.duration)
	}
	for _, marker := range unusedMarkers {
		fmt.Printf("%s:%d: %s\n", marker.file, marker.line, marker.form)
	}
	if len(findings) > 0 || len(unread) > 0 || len(stale) > 0 || len(unusedMarkers) > 0 {
		os.Exit(1)
	}
	fmt.Println("sleepcheck: clean")
}

func diffFailure(base string, err error) string {
	return gatescope.DiffFailure("sleepcheck", base, err)
}

func scan(root string) ([]finding, []unreadable, error) {
	return scanScoped(root, nil)
}

func scanScoped(root string, added map[string]map[int]bool) ([]finding, []unreadable, error) {
	return scanWithWalk(root, added, gatescope.Walk)
}

func scanWithWalk(root string, added map[string]map[int]bool, walk func(string, string, func(string, string)) error) ([]finding, []unreadable, error) {
	var findings []finding
	var unread []unreadable
	err := walk(root, "_test.go", func(path, rel string) {
		if added != nil && !gatescope.Touched(added, root, path) {
			return
		}
		f, ferr := checkFile(path, rel)
		if ferr != nil {
			unread = append(unread, unreadable{file: path, err: ferr})
			return
		}
		findings = append(findings, f...)
	})
	if err != nil {
		return nil, nil, err
	}
	sortFindings(findings)
	return findings, unread, nil
}

func checkFile(path, rel string) ([]finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	timePkg, dot := importAlias(file, "time")
	if dot != nil {
		return []finding{{file: rel, line: fset.Position(dot.Pos()).Line, form: unjudgeable}}, nil
	}
	markers, usedMarkers := systemClockMarkers(fset, file), map[int]bool{}
	if timePkg == "" {
		return unusedMarkers(rel, markers, usedMarkers), nil
	}
	ctxPkg, _ := importAlias(file, "context")
	elapsed := elapsedNames(file, timePkg)
	synctestPkg, _ := importAlias(file, "testing/synctest")
	fakeClockBodies := map[*ast.BlockStmt]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 2 {
			if name, ok := pkgCall(call.Fun, synctestPkg); ok && name == "Test" {
				if body, ok := call.Args[1].(*ast.FuncLit); ok {
					fakeClockBodies[body.Body] = true
				}
			}
		}
		return true
	})

	testingPkg, _ := importAlias(file, "testing")
	var benchmarks []*ast.BlockStmt
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && takesBenchmark(fn.Type, testingPkg) {
			benchmarks = append(benchmarks, fn.Body)
		}
	}
	measures := func(pos token.Pos) bool {
		for _, body := range benchmarks {
			if body.Pos() <= pos && pos < body.End() {
				return true
			}
		}
		return false
	}

	var out []finding
	seenClock := map[int]bool{}
	seenCalls := map[token.Pos]bool{}
	add := func(pos token.Pos, form string, read bool) {
		location := fset.Position(pos)
		if strings.HasPrefix(form, "time.") {
			if read && (seenClock[location.Line] || measures(pos)) {
				return
			}
			if above := location.Line - 1; read && markers[above] != "" {
				usedMarkers[above] = true
				return
			}
			if seenCalls[pos] {
				return
			}
			seenCalls[pos] = true
		} else {
			if seenClock[location.Line] {
				return
			}
			seenClock[location.Line] = true
		}
		out = append(out, finding{file: rel, line: location.Line, column: location.Column, form: form, read: read})
	}

	ast.Inspect(file, func(n ast.Node) bool {
		if body, ok := n.(*ast.BlockStmt); ok && fakeClockBodies[body] {
			return false
		}
		switch node := n.(type) {
		case *ast.ForStmt:
			if node.Cond != nil && readsClock(node.Cond, timePkg, elapsed) {
				add(node.Cond.Pos(), "a loop that waits on the wall clock", false)
			}
		case *ast.BinaryExpr:
			if isOrdering(node.Op) && readsClock(node, timePkg, elapsed) {
				add(node.Pos(), "a deadline compared against the wall clock", false)
			}
		case *ast.CallExpr:
			if name, ok := pkgCall(node.Fun, timePkg); ok && bannedCalls[name] {
				add(node.Pos(), "time."+name, false)
				return true
			}
			if name, ok := pkgCall(node.Fun, timePkg); ok && clockReads[name] {
				add(node.Pos(), "time."+name+systemClock, true)
				return true
			}
			if ctxPkg == "" {
				return true
			}
			name, ok := pkgCall(node.Fun, ctxPkg)
			if !ok || (name != "WithTimeout" && name != "WithDeadline") {
				return true
			}
			for _, arg := range node.Args {
				if readsClock(arg, timePkg, elapsed) {
					add(node.Pos(), "context."+name+" on a wall-clock deadline", false)
					break
				}
			}
		case *ast.SelectorExpr:
			// safety: a call reaches this node after its CallExpr has claimed
			// the position, so only a function taken as a value is reported here.
			if name, ok := pkgCall(node, timePkg); ok && bannedCalls[name] {
				add(node.Pos(), "time."+name+" taken as a value", false)
			}
			if name, ok := pkgCall(node, timePkg); ok && clockReads[name] {
				add(node.Pos(), "time."+name+systemClock+", taken as a value", true)
			}
		}
		return true
	})
	return append(out, unusedMarkers(rel, markers, usedMarkers)...), nil
}

// safety: a dot import puts Sleep in scope unqualified, and an unqualified
// name is indistinguishable from the test's own helper without type
// information this walk does not carry.
func importAlias(file *ast.File, path string) (alias string, dot *ast.ImportSpec) {
	for _, spec := range file.Imports {
		value, err := strconv.Unquote(spec.Path.Value)
		if err != nil || value != path {
			continue
		}
		if spec.Name == nil {
			return path[strings.LastIndex(path, "/")+1:], nil
		}
		if spec.Name.Name == "." {
			return "", spec
		}
		if spec.Name.Name == "_" {
			return "", nil
		}
		return spec.Name.Name, nil
	}
	return "", nil
}

// safety: a rule reading only the comparison misses `elapsed :=
// time.Since(start)` followed by `if elapsed > budget`. A time.Now() stamp is
// untracked: comparing one asserts about a value rather than waiting.
func elapsedNames(file *ast.File, timePkg string) map[string]bool {
	names := map[string]bool{}
	record := func(lhs, rhs []ast.Expr) {
		if len(lhs) != len(rhs) {
			return
		}
		for i, expr := range rhs {
			if !callsElapsed(expr, timePkg) {
				continue
			}
			if ident, ok := lhs[i].(*ast.Ident); ok {
				names[ident.Name] = true
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			record(node.Lhs, node.Rhs)
		case *ast.ValueSpec:
			lhs := make([]ast.Expr, 0, len(node.Names))
			for _, name := range node.Names {
				lhs = append(lhs, name)
			}
			record(lhs, node.Values)
		}
		return true
	})
	return names
}

func readsClock(expr ast.Expr, timePkg string, elapsed map[string]bool) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		switch node := n.(type) {
		case *ast.CallExpr:
			if name, ok := pkgCall(node.Fun, timePkg); ok && clockReads[name] {
				found = true
			}
		case *ast.Ident:
			if elapsed[node.Name] {
				found = true
			}
		}
		return !found
	})
	return found
}

func callsElapsed(expr ast.Expr, timePkg string) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return !found
		}
		if name, ok := pkgCall(call.Fun, timePkg); ok && (name == "Since" || name == "Until") {
			found = true
		}
		return !found
	})
	return found
}

func pkgCall(fun ast.Expr, pkg string) (string, bool) {
	if pkg == "" {
		return "", false
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	ident, ok := sel.X.(*ast.Ident)
	if !ok || ident.Name != pkg || ident.Obj != nil {
		return "", false
	}
	return sel.Sel.Name, true
}

func systemClockMarkers(fset *token.FileSet, file *ast.File) map[int]string {
	reasons := map[int]string{}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if reason, ok := strings.CutPrefix(comment.Text+" ", systemClockMarker+" "); ok {
				reasons[fset.Position(comment.Pos()).Line] = strings.TrimSpace(reason)
			}
		}
	}
	return reasons
}

func unusedMarkers(rel string, markers map[int]string, used map[int]bool) []finding {
	var out []finding
	for line := range markers {
		if !used[line] {
			out = append(out, finding{file: rel, line: line, form: markerUnused})
		}
	}
	return out
}

func takesBenchmark(fn *ast.FuncType, testingPkg string) bool {
	for _, param := range fn.Params.List {
		if pointer, ok := param.Type.(*ast.StarExpr); ok {
			if name, ok := pkgCall(pointer.X, testingPkg); ok && name == "B" {
				return true
			}
		}
	}
	return false
}

func isOrdering(op token.Token) bool {
	return op == token.LSS || op == token.GTR || op == token.LEQ || op == token.GEQ
}

func report(findings []finding) {
	for _, f := range findings {
		if f.form == markerUnused {
			fmt.Printf("%s:%d: %s.\n", f.file, f.line, f.form)
			continue
		}
		instead := alternatives
		if f.read {
			instead = readAlternatives
		}
		fmt.Printf("%s:%d: %s. Instead: %s.\n", f.file, f.line, f.form, instead)
	}
	fmt.Printf("\nsleepcheck: %d finding(s).\n\n", len(findings))
	fmt.Print(advice)
}

// safety: a file the parser rejected carries no verdict, and a run that passes
// it reports health it never established.
func unreadableFailure(unread []unreadable) string {
	lines := make([]string, len(unread))
	for i, u := range unread {
		// safety: a go/parser error already opens with file:line:col, so naming
		// the file again would print it twice.
		text := u.err.Error()
		if !strings.Contains(text, u.file) {
			text = u.file + ": " + text
		}
		lines[i] = text
	}
	sort.Strings(lines)
	return fmt.Sprintf("%s\n\nsleepcheck: %d test file(s) could not be parsed, so this run reached no verdict on them.\n"+
		"Fix: make each file parse, then run the gate again.\n", strings.Join(lines, "\n"), len(unread))
}

func sortFindings(findings []finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].file != findings[j].file {
			return findings[i].file < findings[j].file
		}
		if findings[i].line != findings[j].line {
			return findings[i].line < findings[j].line
		}
		return findings[i].column < findings[j].column
	})
}

// safety: a change that deletes or moves the read below a marker leaves the marker's own line untouched.
func onlyAdded(findings []finding, added map[string]map[int]bool) []finding {
	var out []finding
	for _, f := range findings {
		if f.form == markerUnused || added[f.file][f.line] {
			out = append(out, f)
		}
	}
	return out
}

// safety: an unparseable file outside the scope is not something this run
// claimed to judge. This asks whether the diff names the file, not whether it
// added lines: a change that only deletes lines is the one most likely to
// break parsing.
func onlyChanged(unread []unreadable, root string, added map[string]map[int]bool) []unreadable {
	var out []unreadable
	for _, u := range unread {
		if gatescope.Touched(added, root, u.file) {
			out = append(out, u)
		}
	}
	return out
}

func scopedAdds(root string, staged bool, base string) (map[string]map[int]bool, error) {
	return gatescope.AddedLines(root, staged, base, "*_test.go")
}
