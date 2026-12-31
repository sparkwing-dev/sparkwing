package jobs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

// safety: the marker sits on the line above a top-level test, so the critical
// set lives beside the code it guards and a renamed test keeps its tag.
const criticalTestMarker = "//sparkwing:critical"

var criticalTestFunc = regexp.MustCompile(`^func (Test\w*)\(\s*\w+\s+\*testing\.T\s*\)`)

// perf: a change to one of these files reaches tests the import graph cannot
// see, so its module runs every package.
var wholeModuleTriggers = map[string]string{
	"go.mod": "module requirements changed",
	"go.sum": "module checksums changed",
}

// perf: tests read these files through paths the import graph cannot see, so a
// change under a prefix runs the packages beside it. CHANGELOG.md is left out:
// nearly every change edits it, the docs-mirror and changelog steps judge it
// on every run, and its other readers run under --full.
var nonPackageReaders = []struct {
	prefix string
	dirs   []string
}{
	{".github/", []string{".sparkwing/jobs"}},
	{".github/workflows/release.yaml", []string{"cmd/sparkwing"}},
	{".github/workflows/runner-isolation-proof.yaml", []string{"bin"}},
	{"bin/", []string{".sparkwing/jobs"}},
	{"cmd/sparkwing/help_registry.go", []string{"internal/doccheck"}},
	{"docs/", []string{"internal/doccheck", "cmd/sparkwing"}},
	{"docs/migrations/", []string{"internal/store"}},
	{"docs/billing.md", []string{"internal/store"}},
	{"docs/backup-restore.md", []string{"internal/store"}},
	{"docs/github-actions-runners.md", []string{"internal/controller"}},
	{"docs/observability.md", []string{"internal/controller"}},
	{"docs/api-reference.md", []string{"internal/apiref"}},
	{".tool-versions", []string{".sparkwing/jobs"}},
	{"api/", []string{"internal/apispec", ".sparkwing/jobs"}},
	{"api/openapi.yaml", []string{"internal/doccheck"}},
	{"build/Dockerfile.runner", []string{"internal/doccheck"}},
	{"web/src/", []string{"internal/doccheck"}},
	{"web/src/app/cluster/", []string{"charts"}},
	{"pkg/wingwire/", []string{".sparkwing/jobs"}},
	{"internal/controllerwire/", []string{".sparkwing/jobs"}},
	{"internal/store/store.go", []string{"internal/doccheck"}},
	{"internal/apispec/", []string{".sparkwing/jobs"}},
	{"install/", []string{"cmd/sparkwing", "internal/releaseauth"}},
	{"build/", []string{".sparkwing/jobs", "cmd/sparkwing"}},
	{"examples/", []string{"internal/doccheck"}},
	{"examples/staging-typescript/", []string{".sparkwing/jobs"}},
	{"AGENTS.md", []string{"cmd/sparkwing"}},
	{"CONTRIBUTING.md", []string{"internal/doccheck"}},
	{"DELIVERY.md", []string{".sparkwing/jobs", "internal/doccheck"}},
	{"README.md", []string{"internal/doccheck"}},
	{"VERSIONING.md", []string{"internal/doccheck"}},
	{"web/src/lib/", []string{"internal/controller", "internal/clisurface", "tests/acceptance"}},
}

func readerPackages(module string, modules []string, file string, byDir map[string]string) []string {
	var out []string
	for _, r := range nonPackageReaders {
		if file != r.prefix && !(strings.HasSuffix(r.prefix, "/") && strings.HasPrefix(file, r.prefix)) {
			continue
		}
		for _, dir := range r.dirs {
			if dir == "cmd/sparkwing" && strings.HasPrefix(file, "docs/schemas/") {
				continue
			}
			if owningModule(dir, modules) != module {
				continue
			}
			rel := dir
			if module != "." {
				rel = strings.TrimPrefix(dir, module+"/")
			}
			if pkg, ok := byDir[rel]; ok {
				out = append(out, pkg)
			}
		}
	}
	return out
}

type modulePackage struct {
	importPath string
	dir        string
	imports    []string
	hasGo      bool
}

type affectedTestPlan struct {
	module        string
	reason        string
	whole         bool
	packages      []string
	buildPackages []string
	sources       []string
	critical      map[string][]string
}

const affectedTestGoFlags = "-mod=readonly"

func runAffectedTest(ctx context.Context) error {
	files, scope, err := affectedChangeScope(ctx)
	if err != nil {
		return err
	}
	return runAffectedTestFiles(ctx, files, scope, gateStepHost(ctx), false)
}

// perf: land passes the files a merge of origin/main changed, so a clean merge
// re-runs only the packages main touched instead of the whole gate.
func runAffectedTestFiles(ctx context.Context, files []string, scope string, host hostShape, queued bool) error {
	critical, err := criticalTests(ctx)
	if err != nil {
		return err
	}
	plans, byDir, err := planAffectedModules(ctx, files, critical, affectedTestGoFlags)
	if err != nil {
		return err
	}

	sparkwing.Info(ctx, "affected tests: %s", scope)
	if goChange(files, byDir) == "" {
		sparkwing.Info(ctx, "affected tests: no Go inputs changed; no critical tests selected")
		for i := range plans {
			plans[i].critical = nil
		}
	}
	// safety: acceptance uses dashboard Node packages even in short mode.
	acceptance := byDir["tests/acceptance"]
	nativehost := byDir["sdk/typescript/test/nativehost"]
	var frontendDeps, sdkDeps bool
	for _, p := range plans {
		if slices.Contains(p.packages, acceptance) || len(p.critical[acceptance]) > 0 {
			frontendDeps, sdkDeps = true, true
		}
		if slices.Contains(p.packages, nativehost) || len(p.critical[nativehost]) > 0 {
			sdkDeps = true
		}
	}
	if frontendDeps {
		if err := ensureFrontendDeps(ctx); err != nil {
			return err
		}
	}
	if sdkDeps {
		compiler := filepath.Join(sparkwing.WorkDir(), "sdk", "typescript", "node_modules", "typescript", "bin", "tsc")
		if _, err := os.Stat(compiler); err != nil {
			if _, err := sparkwing.Bash(ctx, "npm --prefix sdk/typescript ci --ignore-scripts --no-audit --no-fund").Run(); err != nil {
				return fmt.Errorf("TypeScript SDK dependencies: %w", err)
			}
		}
	}
	// safety: a nonempty owned flag overrides saved GOFLAGS too, while keeping
	// the Go configuration that supplies private module and proxy settings.
	var timings goTestTimings
	var cutoff string
	start := time.Now()
	defer func() {
		// safety: a step summary replaces its previous value in the store.
		summary := strings.TrimSpace(cutoff + "\n\n" + timings.summary(time.Since(start)))
		if summary != "" {
			sparkwing.Summary(ctx, summary)
		}
	}()
	return withStableProductTestHome("gate-test", func(home string) error {
		if queued {
			var err error
			cutoff, err = runQueuedTestPackages(ctx, plans, host, home, &timings)
			return err
		}
		var failures []string
		for _, group := range affectedTestGroups(plans, goStepParallelism(host)) {
			errs := make([]error, len(group))
			var running sync.WaitGroup
			for i, command := range group {
				running.Go(func() {
					script := productTestScript(fmt.Sprintf("cd %s && GOFLAGS=%s %s", shellQuote(command.module), shellQuote(affectedTestGoFlags), command.command), home)
					errs[i] = timings.run(ctx, script)
				})
			}
			running.Wait()
			for i, err := range errs {
				if err != nil {
					failures = append(failures, describeModuleFailure(group[i].module, err))
				}
			}
		}
		for _, p := range plans {
			sparkwing.Info(ctx, "affected tests: %s", p.describe())
		}
		if len(failures) == 0 {
			return nil
		}
		return fmt.Errorf("go test failed in %d command(s):\n  - %s", len(failures), strings.Join(failures, "\n  - "))
	})
}

func planAffectedModules(ctx context.Context, files []string, critical map[string]map[string][]string, goFlags string) ([]affectedTestPlan, map[string]string, error) {
	modules, err := committedModuleDirs(ctx)
	if err != nil {
		return nil, nil, err
	}
	byDir := map[string]string{}
	var plans []affectedTestPlan
	modulePackages := make(map[string][]modulePackage)
	for _, module := range modules {
		packages, err := listModulePackages(ctx, module, goFlags)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", module, err)
		}
		addRepoPackages(byDir, module, packages)
		modulePackages[module] = packages
		plans = append(plans, planAffectedTests(module, modules, files, packages, critical[module]))
	}
	// safety: local replacements connect committed modules, so their importers
	// join the same closure before commands are grouped by module.
	affected := map[string]bool{}
	for _, p := range plans {
		for _, pkg := range p.sources {
			affected[pkg] = true
		}
	}
	var allPackages []modulePackage
	for _, packages := range modulePackages {
		allPackages = append(allPackages, packages...)
	}
	expandAffectedPackages(affected, allPackages)

	for i := range plans {
		selected := map[string]bool{}
		for _, pkg := range plans[i].packages {
			selected[pkg] = true
		}
		plans[i].buildPackages = nil
		for _, pkg := range modulePackages[plans[i].module] {
			if affected[pkg.importPath] {
				selected[pkg.importPath] = true
			}
			if selected[pkg.importPath] && pkg.hasGo {
				plans[i].buildPackages = append(plans[i].buildPackages, pkg.importPath)
			}
		}
		plans[i].packages = mapKeys(selected)
	}
	return plans, byDir, nil
}

func runAffectedVet(ctx context.Context) error   { return runAffectedCompileCheck(ctx, "vet") }
func runAffectedBuild(ctx context.Context) error { return runAffectedCompileCheck(ctx, "build") }

func runAffectedCompileCheck(ctx context.Context, verb string) error {
	files, scope, err := affectedChangeScope(ctx)
	if err != nil {
		return err
	}
	sparkwing.Info(ctx, "affected go %s: %s", verb, scope)
	return runAffectedCompileFiles(ctx, verb, files)
}

func runAffectedCompileFiles(ctx context.Context, verb string, files []string) error {
	plans, _, err := planAffectedModules(ctx, files, nil, os.Getenv("GOFLAGS"))
	if err != nil {
		return err
	}
	var failures []string
	for _, p := range plans {
		packages := p.packages
		if verb == "build" {
			packages = p.buildPackages
		}
		if len(packages) == 0 {
			continue
		}
		dir, err := filepath.Abs(filepath.Join(regexCheckRoot(), p.module))
		if err != nil {
			return err
		}
		args := quoteAll(packages)
		if verb == "build" {
			args = "-o " + shellQuote(os.DevNull) + " " + args
		}
		script := fmt.Sprintf("env -C %s %s", shellQuote(dir), boundedGoCommand(gateStepHost(ctx), verb, args))
		if _, err := sparkwing.Bash(ctx, script).Env("GOWORK", "auto").Run(); err != nil {
			failures = append(failures, describeModuleFailure(p.module, err))
		}
		sparkwing.Info(ctx, "affected go %s: %s: %d package(s)", verb, p.module, len(packages))
	}
	if len(failures) > 0 {
		return fmt.Errorf("go %s failed:\n  - %s", verb, strings.Join(failures, "\n  - "))
	}
	return nil
}

type affectedTestCommand struct {
	module  string
	command string
}

type affectedShortModule struct {
	plan      affectedTestPlan
	allowance int
}

func affectedShortModules(plans []affectedTestPlan, allowance int) [][]affectedShortModule {
	active, preferred := 0, -1
	for i, p := range plans {
		if len(p.packages) == 0 {
			continue
		}
		active++
		if preferred < 0 || p.module == "." {
			preferred = i
		}
	}
	var groups [][]affectedShortModule
	var together []affectedShortModule
	concurrent := allowance >= active
	for i, p := range plans {
		if len(p.packages) == 0 {
			continue
		}
		width := allowance
		if concurrent {
			width = 1
			if i == preferred {
				width += allowance - active
			}
		}
		module := affectedShortModule{plan: p, allowance: width}
		if concurrent {
			together = append(together, module)
		} else {
			groups = append(groups, []affectedShortModule{module})
		}
	}
	if len(together) > 0 {
		groups = append(groups, together)
	}
	return groups
}

func affectedTestGroups(plans []affectedTestPlan, allowance int) [][]affectedTestCommand {
	var groups [][]affectedTestCommand
	for _, modules := range affectedShortModules(plans, allowance) {
		var group []affectedTestCommand
		for _, module := range modules {
			for _, command := range module.plan.shortCommands(module.allowance) {
				group = append(group, affectedTestCommand{module: module.plan.module, command: command})
			}
		}
		groups = append(groups, group)
	}
	// safety: a failure in one short module cannot narrow another module's
	// coverage or let a full critical command cross the global short join.
	for _, p := range plans {
		if command := p.criticalCommand(allowance); command != "" {
			groups = append(groups, []affectedTestCommand{{module: p.module, command: command}})
		}
	}
	return groups
}

const storeTestPackage = "github.com/sparkwing-dev/sparkwing/internal/store"

func (p affectedTestPlan) shortAllocation(parallelism int) ([]string, int, []string) {
	patterns := storeShortTestPatterns()
	if p.module == "." && slices.Contains(p.packages, storeTestPackage) && parallelism >= len(patterns) && (len(p.packages) == 1 || parallelism > len(patterns)) {
		others := slices.DeleteFunc(slices.Clone(p.packages), func(pkg string) bool { return pkg == storeTestPackage })
		return others, parallelism - len(patterns), patterns[:]
	}
	return p.packages, parallelism, nil
}

func shortTestCommand(runtimeWidth, compileWidth int, packages []string, pattern string) string {
	args := "-short -timeout " + productGoTestTimeout + " "
	if pattern != "" {
		args += "-run " + shellQuote(pattern) + " "
	}
	return goCommandWithLimits(runtimeWidth, compileWidth, "test", args+quoteAll(packages))
}

func (p affectedTestPlan) shortCommands(parallelism int) []string {
	var out []string
	packages, width, patterns := p.shortAllocation(parallelism)
	if len(packages) > 0 {
		out = append(out, shortTestCommand(width, width, packages, ""))
	}
	for _, pattern := range patterns {
		out = append(out, shortTestCommand(1, 1, []string{storeTestPackage}, pattern))
	}
	return out
}

func (p affectedTestPlan) criticalCommand(parallelism int) string {
	if len(p.critical) == 0 {
		return ""
	}
	return goCommandAt(parallelism, "test", criticalTestArgs(p.critical, mapKeys(p.critical)))
}

// perf: measured store costs balance these initials; the complement also covers
// future nonASCII names without maintaining a list of test functions.
func storeShortTestPatterns() [3]string {
	return [3]string{
		`^(Test|Fuzz|Example)([BCGHJKQTZ].*)?$`,
		`^(Test|Fuzz|Example)[LMNOSUVW].*$`,
		`^(Test|Fuzz|Example)[^BCGHJKQTZLMNOSUVW].*$`,
	}
}

func criticalTestArgs(critical map[string][]string, packages []string) string {
	pkgs := mapKeys(critical)
	var names []string
	for _, pkg := range pkgs {
		names = append(names, critical[pkg]...)
	}
	sort.Strings(names)
	names = dedupe(names)
	run := shellQuote("^(" + strings.Join(names, "|") + ")$")
	return "-timeout " + productGoTestTimeout + " -run " + run + " " + quoteAll(packages)
}

func (p affectedTestPlan) describe() string {
	if p.whole {
		return fmt.Sprintf("%s: every package, because %s", p.module, p.reason)
	}
	count := 0
	for _, tests := range p.critical {
		count += len(tests)
	}
	return fmt.Sprintf("%s: %d affected package(s), %d critical test(s) in %d package(s)",
		p.module, len(p.packages), count, len(p.critical))
}

func planAffectedTests(module string, modules, files []string, packages []modulePackage, critical map[string][]string) affectedTestPlan {
	p := affectedTestPlan{module: module}
	byDir := make(map[string]string, len(packages))
	for _, pkg := range packages {
		byDir[pkg.dir] = pkg.importPath
	}
	changed := map[string]bool{}
	readers := map[string]bool{}
	for _, f := range files {
		if f == "CHANGELOG.md" || strings.HasPrefix(f, "pkg/docs/") && strings.HasSuffix(f, ".md") || strings.HasPrefix(f, "pkg/docs/mirror/") && strings.HasSuffix(f, ".json") {
			continue
		}
		for _, pkg := range readerPackages(module, modules, f, byDir) {
			readers[pkg] = true
		}
		rel, ok := moduleRelative(module, modules, f)
		if !ok {
			continue
		}
		if why, ok := wholeModuleTriggers[rel]; ok {
			p.whole, p.reason = true, why
			continue
		}
		pkg := owningPackage(rel, byDir)
		if strings.HasSuffix(rel, ".go") && !isTestdataPath(rel) {
			pkg = byDir[path.Dir(rel)]
			if pkg == "" {
				p.whole, p.reason = true, "a changed Go file no longer has a package"
			}
		}
		if pkg != "" {
			changed[pkg] = true
		}
	}
	// safety: test imports count too, because a package can exercise another
	// package without importing it in production.
	affected := changed
	expandAffectedPackages(affected, packages)
	for _, pkg := range packages {
		if p.whole {
			affected[pkg.importPath] = true
		}
	}
	p.sources = mapKeys(affected)
	for pkg := range readers {
		affected[pkg] = true
	}
	p.packages = mapKeys(affected)
	for _, pkg := range packages {
		if pkg.hasGo && affected[pkg.importPath] {
			p.buildPackages = append(p.buildPackages, pkg.importPath)
		}
	}
	p.critical = map[string][]string{}
	for dir, tests := range critical {
		pkg, ok := byDir[dir]
		if !ok {
			continue
		}
		p.critical[pkg] = tests
	}
	return p
}

func expandAffectedPackages(affected map[string]bool, packages []modulePackage) {
	for added := true; added; {
		added = false
		for _, pkg := range packages {
			if affected[pkg.importPath] {
				continue
			}
			for _, dep := range pkg.imports {
				if affected[dep] {
					affected[pkg.importPath], added = true, true
					break
				}
			}
		}
	}
}

// safety: modules nest, so a file belongs to the module with the longest
// matching directory, the rule owningModule applies for the race step.
func moduleRelative(module string, modules []string, file string) (string, bool) {
	dir := filepath.ToSlash(filepath.Dir(file))
	if owningModule(dir, modules) != module {
		return "", false
	}
	if module == "." {
		return file, true
	}
	rel, ok := strings.CutPrefix(file, module+"/")
	return rel, ok
}

// perf: a file outside every package, such as testdata or an embedded asset
// below a package, charges the nearest package above it.
func owningPackage(rel string, byDir map[string]string) string {
	dir := path.Dir(rel)
	for {
		if pkg, ok := byDir[dir]; ok {
			return pkg
		}
		if dir == "." || dir == "/" || dir == "" {
			return ""
		}
		dir = path.Dir(dir)
	}
}

func listModulePackages(ctx context.Context, module, goFlags string) ([]modulePackage, error) {
	format := `{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}{{"\t"}}{{if or .GoFiles .CgoFiles}}1{{else}}0{{end}}`
	out, err := sparkwing.Bash(ctx, fmt.Sprintf("cd %s && go list -e -f %s ./...", shellQuote(module), shellQuote(format))).Env("GOWORK", "auto").Env("GOFLAGS", goFlags).String()
	if err != nil {
		return nil, fmt.Errorf("list module packages: %w", err)
	}
	root, err := filepath.Abs(filepath.Join(regexCheckRoot(), module))
	if err != nil {
		return nil, err
	}
	var packages []modulePackage
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 1<<20), 16<<20)
	for scanner.Scan() {
		fields := strings.SplitN(scanner.Text(), "\t", 4)
		if len(fields) != 4 || strings.Contains("/"+fields[0]+"/", "/node_modules/") {
			continue
		}
		rel, err := filepath.Rel(root, fields[1])
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		packages = append(packages, modulePackage{importPath: fields[0], dir: filepath.ToSlash(rel), imports: strings.Fields(fields[2]), hasGo: fields[3] == "1"})
	}
	return packages, scanner.Err()
}

// safety: deletions and renames count, because removing a file changes what
// its package compiles; and an untracked file the gate will
// judge counts when nothing is staged.
func affectedChangeScope(ctx context.Context) ([]string, string, error) {
	staged, err := stagedNames(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("list the staged change: %w", err)
	}
	if len(staged) > 0 {
		files, err := listNames(ctx, "diff --cached -z --name-only --no-renames")
		if err != nil {
			return nil, "", err
		}
		return files, fmt.Sprintf("%d staged file(s)", len(files)), nil
	}
	base, baseline, err := resolveGateBase(ctx)
	if err != nil {
		return nil, "", err
	}
	changed, err := listNames(ctx, "diff -z --name-only --no-renames "+base)
	if err != nil {
		return nil, "", fmt.Errorf("list the change since %s: %w", base, err)
	}
	untracked, err := listNames(ctx, "ls-files -z --others --exclude-standard")
	if err != nil {
		return nil, "", fmt.Errorf("list untracked files: %w", err)
	}
	files := append(changed, untracked...)
	return files, fmt.Sprintf("nothing staged, so %d file(s) in %s", len(files), baseline), nil
}

// safety: a marker that does not sit above a test fails, so the set cannot drift.
func criticalTests(ctx context.Context) (map[string]map[string][]string, error) {
	files, err := listNames(ctx, `ls-files -z -- '*_test.go'`)
	if err != nil {
		return nil, fmt.Errorf("list the tracked test files: %w", err)
	}
	modules, err := committedModuleDirs(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string][]string{}
	var bad []string
	for _, f := range files {
		if strings.Contains(f, "node_modules/") || isTestdataPath(f) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(regexCheckRoot(), f))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read tracked test file %s: %w", f, err)
		}
		tests, misplaced := scanCriticalTests(string(data))
		for _, line := range misplaced {
			bad = append(bad, fmt.Sprintf("%s:%d", f, line))
		}
		if len(tests) == 0 {
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(f))
		module := owningModule(dir, modules)
		if module == "" {
			continue
		}
		rel := dir
		if module != "." {
			rel = strings.TrimPrefix(strings.TrimPrefix(dir, module), "/")
			if rel == "" {
				rel = "."
			}
		}
		if out[module] == nil {
			out[module] = map[string][]string{}
		}
		out[module][rel] = append(out[module][rel], tests...)
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("%s must sit on the line directly above a top-level func TestXxx(t *testing.T):\n  - %s",
			criticalTestMarker, strings.Join(bad, "\n  - "))
	}
	return out, nil
}

func scanCriticalTests(src string) (tests []string, misplaced []int) {
	lines := strings.Split(src, "\n")
	for i, line := range lines {
		if strings.TrimRight(line, " \t\r") != criticalTestMarker {
			continue
		}
		if i+1 < len(lines) {
			if m := criticalTestFunc.FindStringSubmatch(lines[i+1]); m != nil {
				tests = append(tests, m[1])
				continue
			}
		}
		misplaced = append(misplaced, i+1)
	}
	return tests, misplaced
}

func quoteAll(pkgs []string) string {
	quoted := make([]string, len(pkgs))
	for i, p := range pkgs {
		quoted[i] = shellQuote(p)
	}
	return strings.Join(quoted, " ")
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

const browserFixturePackage = "./internal/web/browserfixture"

// perf: the dashboard's unit and lint suites judge web/ alone. The production
// build feeds the browser smoke, which also serves the Go fixture, so both run
// when web/ or any package that fixture builds changed.
func skipFrontendUnlessTouched(browser bool) sparkwing.SkipPredicate {
	return func(ctx context.Context) bool {
		why, err := frontendChange(ctx, browser)
		switch {
		case err != nil:
			sparkwing.Info(ctx, "frontend: running, because its inputs could not be judged: %v", err)
			return false
		case why != "":
			sparkwing.Info(ctx, "frontend: running, because %s", why)
			return false
		}
		sparkwing.Info(ctx, "frontend: skipping, because the change touches nothing this suite judges")
		return true
	}
}

func frontendChange(ctx context.Context, browser bool) (string, error) {
	files, _, err := affectedChangeScope(ctx)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if strings.HasPrefix(f, "web/") {
			return f + " changed", nil
		}
	}
	if !browser {
		return "", nil
	}
	modules, err := committedModuleDirs(ctx)
	if err != nil {
		return "", err
	}
	packages, err := listModulePackages(ctx, ".", os.Getenv("GOFLAGS"))
	if err != nil {
		return "", err
	}
	byDir := make(map[string]string, len(packages))
	for _, pkg := range packages {
		byDir[pkg.dir] = pkg.importPath
	}
	deps, err := sparkwing.Bash(ctx, "go list -deps "+browserFixturePackage).Env("GOWORK", "auto").String()
	if err != nil {
		return "", fmt.Errorf("list the browser fixture's packages: %w", err)
	}
	built := map[string]bool{}
	for _, dep := range strings.Fields(deps) {
		built[dep] = true
	}
	return fixtureChange(files, modules, byDir, built), nil
}

// perf: Markdown and tests in a package the fixture builds leave what it serves
// unchanged, and nearly every change carries a changelog entry into pkg/docs.
func fixtureChange(files, modules []string, byDir map[string]string, built map[string]bool) string {
	for _, f := range files {
		rel, ok := moduleRelative(".", modules, f)
		if !ok {
			continue
		}
		if _, whole := wholeModuleTriggers[rel]; whole {
			return f + " changed"
		}
		if strings.HasSuffix(rel, ".md") || strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "pkg/docs/mirror/") && strings.HasSuffix(rel, ".json") {
			continue
		}
		if pkg := owningPackage(rel, byDir); built[pkg] {
			return fmt.Sprintf("%s changed, which the browser fixture builds", pkg)
		}
	}
	return ""
}

func addRepoPackages(byDir map[string]string, module string, packages []modulePackage) {
	for _, pkg := range packages {
		dir := pkg.dir
		if module != "." {
			dir = path.Join(filepath.ToSlash(module), dir)
		}
		byDir[dir] = pkg.importPath
	}
}

// perf: module-wide Go checks add no coverage to documentation-only changes.
// Package-local Markdown still selects its package tests.
func goChange(files []string, byDir map[string]string) string {
	for _, f := range files {
		switch {
		case strings.HasSuffix(f, ".md"):
			continue
		case strings.HasSuffix(f, ".go"):
			return f + " changed"
		case path.Base(f) == "go.mod" || path.Base(f) == "go.sum" || path.Base(f) == ".golangci.yml" || f == "internal/store/schema.sql":
			return f + " changed"
		}
		if pkg := owningPackage(f, byDir); pkg != "" {
			return fmt.Sprintf("%s changed, which %s owns", f, pkg)
		}
	}
	return ""
}

func repoGoChange(ctx context.Context) (string, error) {
	files, _, err := affectedChangeScope(ctx)
	if err != nil {
		return "", err
	}
	return repoGoFilesChange(ctx, files, os.Getenv("GOFLAGS"))
}

func repoGoFilesChange(ctx context.Context, files []string, goFlags string) (string, error) {
	byDir, err := repoPackageDirs(ctx, goFlags)
	if err != nil {
		return "", err
	}
	return goChange(files, byDir), nil
}

func repoPackageDirs(ctx context.Context, goFlags string) (map[string]string, error) {
	modules, err := committedModuleDirs(ctx)
	if err != nil {
		return nil, err
	}
	byDir := map[string]string{}
	for _, module := range modules {
		packages, err := listModulePackages(ctx, module, goFlags)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", module, err)
		}
		addRepoPackages(byDir, module, packages)
	}
	return byDir, nil
}

// safety: an unjudgeable change runs the step, so a broken scope can only widen it.
func skipUnlessGoTouched(step string) sparkwing.SkipPredicate {
	return func(ctx context.Context) bool {
		why, err := repoGoChange(ctx)
		switch {
		case err != nil:
			sparkwing.Info(ctx, "%s: running, because the change could not be judged: %v", step, err)
			return false
		case why != "":
			sparkwing.Info(ctx, "%s: running, because %s", step, why)
			return false
		}
		sparkwing.Info(ctx, "%s: skipping, because the change touches no Go source; hosted CI verifies main", step)
		return true
	}
}

func skipTypeScriptSDKUnlessTouched(ctx context.Context) bool {
	suite, why := typeScriptSuite(ctx)
	if suite == typeScriptSuiteNone {
		sparkwing.Info(ctx, "sdk-typescript: skipping, because the change touches no TypeScript SDK or example, Go source or docs page; hosted CI verifies main")
		return true
	}
	sparkwing.Info(ctx, "sdk-typescript: running, because %s", why)
	return false
}

const (
	typeScriptSuiteNone = ""
	typeScriptSuiteDocs = "docs"
	typeScriptSuiteFull = "full"
)

// safety: an unjudgeable change runs the whole suite, so a broken scope can only widen it.
func typeScriptSuite(ctx context.Context) (string, string) {
	files, _, err := affectedChangeScope(ctx)
	if err != nil {
		return typeScriptSuiteFull, fmt.Sprintf("the change could not be judged: %v", err)
	}
	goWhy, err := repoGoFilesChange(ctx, files, os.Getenv("GOFLAGS"))
	if err != nil {
		return typeScriptSuiteFull, fmt.Sprintf("the change could not be judged: %v", err)
	}
	return typeScriptSuiteFor(files, goWhy)
}

// perf: a docs-only change runs just the docs' TypeScript snippet and reference
// checks, so a broken example cannot land unseen while docs edits stay cheap.
func typeScriptSuiteFor(files []string, goWhy string) (string, string) {
	for _, f := range files {
		if strings.HasPrefix(f, "sdk/typescript/") || strings.HasPrefix(f, "examples/staging-typescript/") {
			return typeScriptSuiteFull, f + " changed"
		}
	}
	if goWhy != "" {
		return typeScriptSuiteFull, goWhy
	}
	for _, f := range files {
		if strings.HasPrefix(f, "docs/") && strings.HasSuffix(f, ".md") {
			return typeScriptSuiteDocs, f + " changed, so only the docs' TypeScript blocks are checked"
		}
	}
	return typeScriptSuiteNone, ""
}
