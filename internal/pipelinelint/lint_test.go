package pipelinelint

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

func lintSource(t *testing.T, src string) []Finding {
	t.Helper()
	return lintFiles(t, map[string]string{"pipeline.go": src})
}

func lintFiles(t *testing.T, files map[string]string) []Finding {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	findings, err := AnalyzeSource(dir)
	if err != nil {
		t.Fatalf("AnalyzeSource: %v", err)
	}
	return findings
}

func countRule(findings []Finding, rule string) int {
	n := 0
	for _, f := range findings {
		if f.Rule == rule {
			n++
		}
	}
	return n
}

const fixtureHeader = `package jobs

import (
	"context"
	"os"
	"runtime"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

type P struct{ sparkwing.Base }

`

func TestPlanIO_FlagsServicesInPlanBody(t *testing.T) {
	src := `package jobs

import (
	"context"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
	"github.com/sparkwing-dev/sparkwing/sparkwing/services"
)

type P struct{ sparkwing.Base }

func (p *P) Plan(ctx context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	services.WithServicesAddrs(ctx, nil, nil)
	return nil
}`
	findings := lintSource(t, src)
	if got := countRule(findings, rulePlanIO); got != 1 {
		t.Fatalf("plan-io findings = %d, want 1: %+v", got, findings)
	}
}

func TestPlanIO_FlagsShellAndFileCallsInPlanBody(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	sparkwing.Bash(context.Background(), "echo hi").Run()
	os.ReadFile("/etc/hosts")
	return nil
}`
	findings := lintSource(t, src)
	if got := countRule(findings, rulePlanIO); got != 2 {
		t.Fatalf("plan-io findings = %d, want 2: %+v", got, findings)
	}
}

func TestPlanIO_AllowsIOInsideJobAndSkipIfClosures(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	sparkwing.Job(plan, "build", func(ctx context.Context) error {
		sparkwing.Bash(ctx, "make build").Run()
		os.ReadFile("/tmp/x")
		return nil
	}).SkipIf(func(ctx context.Context) bool {
		return os.Getenv("SKIP") == "1"
	})
	return nil
}`
	findings := lintSource(t, src)
	if len(findings) != 0 {
		t.Fatalf("expected no findings for I/O inside closures, got: %+v", findings)
	}
}

func TestPlanRuntimeBranch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		condition string
		want      []string
	}{
		{"environment variable", `os.Getenv("ENV") == "prod"`, []string{rulePlanRuntimeBranch}},
		{"operating system", `runtime.GOOS == "linux"`, []string{rulePlanRuntimeBranch}},
		{"granted runner", `sparkwing.Runner(ctx).HasLabel("local")`, []string{rulePlanRuntimeBranch}},
		{"path check", `filepath.IsLocal("build/out")`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := `package jobs

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

type P struct{ sparkwing.Base }

func (p *P) Plan(ctx context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	if ` + tc.condition + ` {
		sparkwing.Job(plan, "a", func(context.Context) error { return nil })
	}
	return nil
}`
			var got []string
			for _, f := range lintSource(t, src) {
				got = append(got, f.Rule)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunnerLabel_FlagsBlankLabel(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	sparkwing.Job(plan, "a", nil).Requires("gpu", "  ")
	return nil
}`
	findings := lintSource(t, src)
	if got := countRule(findings, ruleRunnerLabel); got != 1 {
		t.Fatalf("runner-label findings = %d, want 1: %+v", got, findings)
	}
}

func TestRunnerLabel_FlagsInlineWithRequires(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	sparkwing.Job(plan, "a", nil).Inline().Requires("gpu")
	return nil
}`
	findings := lintSource(t, src)
	if got := countRule(findings, ruleRunnerLabel); got != 1 {
		t.Fatalf("runner-label findings = %d, want 1: %+v", got, findings)
	}
}

func TestRunnerLabel_CleanRequiresIsAllowed(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	sparkwing.Job(plan, "a", nil).Requires("gpu", "arch=arm64")
	return nil
}`
	findings := lintSource(t, src)
	if got := countRule(findings, ruleRunnerLabel); got != 0 {
		t.Fatalf("runner-label findings = %d, want 0: %+v", got, findings)
	}
}

func TestUnusedRef_FlagsBlankAssignAndBareStatement(t *testing.T) {
	src := fixtureHeader + `type Out struct{ Tag string }

func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	build := sparkwing.Job(plan, "build", nil)
	_ = sparkwing.RefTo[Out](build)
	sparkwing.RefTo[Out](build)
	return nil
}`
	findings := lintSource(t, src)
	if got := countRule(findings, ruleUnusedRef); got != 2 {
		t.Fatalf("unused-ref findings = %d, want 2: %+v", got, findings)
	}
}

func TestUnusedRef_ConsumedRefIsAllowed(t *testing.T) {
	src := fixtureHeader + `type Out struct{ Tag string }

func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	build := sparkwing.Job(plan, "build", nil)
	ref := sparkwing.RefTo[Out](build)
	sparkwing.Job(plan, "deploy", &deployer{Build: ref}).Needs(build)
	return nil
}

type deployer struct {
	sparkwing.Base
	Build sparkwing.Ref[Out]
}`
	findings := lintSource(t, src)
	if got := countRule(findings, ruleUnusedRef); got != 0 {
		t.Fatalf("unused-ref findings = %d, want 0: %+v", got, findings)
	}
}

func TestAnalyzeSource_IgnoresNonPipelineMethodsNamedPlan(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(s string) error {
	os.ReadFile(s)
	return nil
}`
	findings := lintSource(t, src)
	if len(findings) != 0 {
		t.Fatalf("a non-pipeline Plan(string) must not be analyzed, got: %+v", findings)
	}
}

func TestAnalyzeSource_TagsFindingWithReceiverType(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	os.ReadFile("/x")
	return nil
}`
	findings := lintSource(t, src)
	if len(findings) != 1 || findings[0].Pipeline != "P" {
		t.Fatalf("finding should be tagged with receiver type P: %+v", findings)
	}
	if findings[0].Line == 0 || findings[0].File == "" {
		t.Fatalf("finding should carry a source location: %+v", findings[0])
	}
}

func TestGuardMisuse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		guards string
		want   string
	}{
		{
			"token in both lists",
			"{when: ['where:controller'], unless: ['where:controller']}",
			`guard "where:controller" is in both when and unless; the pipeline can never dispatch`,
		},
		{
			"both locations",
			"{when: ['where:local', 'where:controller']}",
			"when lists both where:local and where:controller, which are mutually exclusive; the pipeline can never dispatch",
		},
		{
			"duplicate in when",
			"{when: ['git:branch=main', 'git:branch=main']}",
			`duplicate guard "git:branch=main" in when`,
		},
		{
			"duplicate in unless",
			"{unless: ['git:branch=main', 'git:branch=main']}",
			`duplicate guard "git:branch=main" in unless`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := projectconfig.Parse([]byte("pipelines: [{name: deploy, entrypoint: Deploy, guards: " + tc.guards + "}]"))
			if err != nil {
				t.Fatal(err)
			}
			want := []Finding{{Rule: ruleGuardMisuse, Pipeline: "deploy", Message: tc.want}}
			if got := analyzeGuards(cfg.Registry()); !slices.Equal(got, want) {
				t.Fatalf("findings = %+v, want %+v", got, want)
			}
		})
	}
}

func TestGuardMisuse_CleanGuardsPass(t *testing.T) {
	cfg := &pipelines.Config{Pipelines: []pipelines.Pipeline{{
		Name:       "deploy",
		Entrypoint: "Deploy",
		Guards:     pipelines.Guards{Require: []string{"where:controller"}, Reject: []string{"git:branch=main"}},
	}}}
	if findings := analyzeGuards(cfg); len(findings) != 0 {
		t.Fatalf("clean guards should produce no findings: %+v", findings)
	}
}

func TestRules_EveryRuleIsDocumented(t *testing.T) {
	want := map[string]bool{
		rulePlanIO: false, rulePlanRuntimeBranch: false, ruleRunnerLabel: false,
		ruleUnusedRef: false, ruleGuardMisuse: false,
	}
	for _, d := range Rules() {
		if _, ok := want[d.Name]; !ok {
			t.Fatalf("Rules() returned undocumented rule %q", d.Name)
		}
		if d.Forbids == "" || d.Why == "" {
			t.Fatalf("rule %q missing forbids/why", d.Name)
		}
		want[d.Name] = true
	}
	for name, seen := range want {
		if !seen {
			t.Fatalf("rule %q has no RuleDoc", name)
		}
	}
}

func TestAnalyze_SortsFindingsByLocation(t *testing.T) {
	src := fixtureHeader + `func (p *P) Plan(_ context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {
	os.ReadFile("/a")
	os.Getenv("B")
	return nil
}`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := Analyze(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 2 {
		t.Fatalf("want 2 findings, got %+v", findings)
	}
	if findings[0].Line > findings[1].Line {
		t.Fatalf("findings not sorted by line: %+v", findings)
	}
}

func TestChainSplitAcrossStatementsIsChecked(t *testing.T) {
	const src = `package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

type P struct{ sw.Base }

func (P) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	build := sw.Job(plan, "build", func(context.Context) error { return nil })
	build.Requires("")
	return nil
}
`
	findings := lintSource(t, src)
	if got := countRule(findings, ruleRunnerLabel); got != 1 {
		t.Fatalf("got %d %s findings for a job labeled on the next line, want 1: %+v", got, ruleRunnerLabel, findings)
	}
}

func lineOf(src, needle string) int {
	for i, line := range strings.Split(src, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	return 0
}

func TestPlanIO_FollowingAPlanIntoASamePackageHelper(t *testing.T) {
	const io = "\t_, _ = sparkwing.Bash(ctx, \"git rev-parse HEAD\").String()\n\treturn nil\n"
	plan := func(body string) string {
		return fixtureHeader + "func (p *P) Plan(ctx context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {\n" + body + "}\n"
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  int
		at    string
	}{
		{
			name: "a helper called twice is reported once, where it is written",
			files: map[string]string{"pipeline.go": plan(
				"\tif err := describe(ctx); err != nil {\n\t\treturn err\n\t}\n\treturn describe(ctx)\n",
			) +
				"\nfunc describe(ctx context.Context) error {\n" + io + "}\n"},
			want: 1, at: "pipeline.go",
		},
		{
			name:  "a helper in another file resolves against that file's imports",
			files: map[string]string{"pipeline.go": plan("\treturn describe(ctx)\n"), "helper.go": helperFileAliasedImport},
			want:  1, at: "helper.go",
		},
		{
			name: "each Plan in the package reports the helper it calls",
			files: map[string]string{"pipeline.go": plan("\treturn describe(ctx)\n") +
				"\ntype Q struct{ sparkwing.Base }\n" +
				"\nfunc (q *Q) Plan(ctx context.Context, plan *sparkwing.Plan, _ sparkwing.NoInputs, _ sparkwing.RunContext) error {\n\treturn describe(ctx)\n}\n" +
				"\nfunc describe(ctx context.Context) error {\n" + io + "}\n"},
			want: 2, at: "pipeline.go",
		},
		{
			name: "the follow stops after one level",
			files: map[string]string{"pipeline.go": plan("\treturn outer(ctx)\n") +
				"\nfunc outer(ctx context.Context) error { return inner(ctx) }\n" +
				"\nfunc inner(ctx context.Context) error {\n" + io + "}\n"},
			want: 0,
		},
		{
			name: "a method on the pipeline is not followed",
			files: map[string]string{"pipeline.go": plan("\treturn p.describe(ctx)\n") +
				"\nfunc (p *P) describe(ctx context.Context) error {\n" + io + "}\n"},
			want: 0,
		},
		{
			name: "a method call does not resolve to a package function sharing its name",
			files: map[string]string{"pipeline.go": plan("\treturn p.describe(ctx)\n") +
				"\nfunc (p *P) describe(context.Context) error { return nil }\n" +
				"\nfunc describe(ctx context.Context) error {\n" + io + "}\n"},
			want: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			findings := lintFiles(t, tc.files)
			got := countRule(findings, rulePlanIO)
			if got != tc.want {
				t.Fatalf("plan-io findings = %d, want %d: %+v", got, tc.want, findings)
			}
			if tc.at == "" {
				return
			}
			wantLine := lineOf(tc.files[tc.at], ".Bash(")
			for _, f := range findings {
				if f.Rule != rulePlanIO {
					continue
				}
				if filepath.Base(f.File) != tc.at {
					t.Errorf("finding points at %s, want %s; the author edits the file that wrote the I/O", f.File, tc.at)
				}
				if f.Line != wantLine {
					t.Errorf("finding points at line %d, want %d; a wrong line sends the author to the wrong call", f.Line, wantLine)
				}
				if f.Pipeline == "" {
					t.Error("finding names no pipeline, so the author cannot tell which Plan to fix")
				}
			}
		})
	}
}

const helperFileAliasedImport = `package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

func describe(ctx context.Context) error {
	_, _ = sw.Bash(ctx, "git rev-parse HEAD").String()
	return nil
}
`
