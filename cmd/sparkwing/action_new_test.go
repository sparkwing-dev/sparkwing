package main

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/module"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/pipelinelint"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/testsupport/testenv"
	"github.com/sparkwing-dev/sparkwing/sparkwing"
)

func TestBuiltinTemplatesRenderLintClean(t *testing.T) {
	for _, shape := range builtinShapes {
		t.Run(shape.Name, func(t *testing.T) {
			rendered := renderBuiltinTemplate("sample-report", "", shape.src)

			if _, err := parser.ParseFile(token.NewFileSet(), "job.go", rendered, parser.AllErrors); err != nil {
				t.Fatalf("rendered template does not parse as Go: %v", err)
			}

			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "job.go"), []byte(rendered), 0o644); err != nil {
				t.Fatal(err)
			}
			findings, err := pipelinelint.AnalyzeSource(dir)
			if err != nil {
				t.Fatalf("AnalyzeSource: %v", err)
			}
			if len(findings) > 0 {
				t.Fatalf("template %q is not lint-clean: %+v", shape.Name, findings)
			}
		})
	}
}

func TestShapesDeclareTheTriggerOfTheirEvent(t *testing.T) {
	want := map[string]pipelines.Triggers{
		"minimal":           {},
		"build-test-deploy": {},
		"ci-pr-check":       {PullRequest: &pipelines.PullRequestTrigger{}},
		"release":           {},
		"scheduled-report":  {Schedule: pipelines.ScheduleTriggers{{Cron: "0 9 * * *", Where: pipelines.ScheduleWhereLocal}}},
		"merge-queue":       {},
	}
	for _, shape := range builtinShapes {
		t.Run(shape.Name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, projectconfig.Filename)
			if err := os.WriteFile(path, []byte("pipelines: []\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			trigger, err := resolveTrigger(shape, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := addPipeline(dir, "sample", false, trigger); err != nil {
				t.Fatal(err)
			}
			cfg, err := projectconfig.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Registry().Pipelines; len(got) != 1 || !reflect.DeepEqual(got[0].On, want[shape.Name]) {
				t.Fatalf("pipelines = %+v, want one with triggers %+v", got, want[shape.Name])
			}
		})
	}
}

func TestGoJobFilename(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain kebab", "release", "release.go"},
		{"multi-word kebab", "build-test-deploy", "build_test_deploy.go"},
		{"trailing -test would shadow as Go test file", "backend-test", "backend_test_pipeline.go"},
		{"single-word _test", "test", "test.go"},
		{"already-snake _test suffix", "smoke-test", "smoke_test_pipeline.go"},
		{"trailing -linux would build-tag the file", "frontend-linux", "frontend_linux_pipeline.go"},
		{"trailing -darwin", "agent-darwin", "agent_darwin_pipeline.go"},
		{"trailing -windows", "service-windows", "service_windows_pipeline.go"},
		{"single-word linux is fine", "linux", "linux.go"},
		{"trailing -arm64", "worker-arm64", "worker_arm64_pipeline.go"},
		{"trailing -amd64", "service-amd64", "service_amd64_pipeline.go"},
		{"trailing -linux-amd64 (last token reserved)", "service-linux-amd64", "service_linux_amd64_pipeline.go"},
		{"trailing -windows-arm64", "agent-windows-arm64", "agent_windows_arm64_pipeline.go"},
		{"trailing -linux-test", "smoke-linux-test", "smoke_linux_test_pipeline.go"},
		{"reserved token mid-name is fine", "deploy-linux-server", "deploy_linux_server.go"},
		{"underscore prefix would be excluded by go build", "_internal", "pipeline__internal.go"},
		{"dot prefix would be excluded by go build", ".hidden", "pipeline_.hidden.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := goJobFilename(tc.in)
			if got != tc.want {
				t.Fatalf("goJobFilename(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestEveryTriggerBlockParses(t *testing.T) {
	for _, event := range triggerEventNames {
		t.Run(event, func(t *testing.T) {
			block, ok := triggerBlocks[event]
			if !ok {
				t.Fatalf("--on offers %q with no block to write", event)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, projectconfig.Filename)
			if err := os.WriteFile(path, []byte("pipelines: []\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			body := block
			if body != "" {
				body = "    on:\n" + body
			}
			if err := addPipeline(dir, "sample", false, body); err != nil {
				t.Fatal(err)
			}
			cfg, err := projectconfig.Load(path)
			if err != nil {
				t.Fatalf("--on %s emits yaml the parser rejects: %v", event, err)
			}
			on := cfg.Registry().Pipelines[0].On
			if event == "manual" {
				if !reflect.DeepEqual(on, pipelines.Triggers{}) {
					t.Errorf("--on manual declared %+v; it is the opt-out", on)
				}
				return
			}
			if reflect.DeepEqual(on, pipelines.Triggers{}) {
				t.Errorf("--on %s decoded to no trigger at all", event)
			}
		})
	}
}

func TestOnOverridesTheShapeDefault(t *testing.T) {
	cases := []struct {
		shape    string
		on       []string
		explicit bool
		want     string
	}{
		{"minimal", []string{"pull_request"}, true, "pull_request"},
		{"ci-pr-check", []string{"manual"}, true, ""},
		{"ci-pr-check", nil, false, "pull_request"},
		{"scheduled-report", nil, false, "schedule"},
		{"release", nil, false, ""},
		{"release", []string{"push"}, true, "push"},
	}
	for _, tc := range cases {
		shape, ok := builtinShapeByName(tc.shape)
		if !ok {
			t.Fatalf("no shape %q", tc.shape)
		}
		got, err := resolveTrigger(shape, tc.on, tc.explicit)
		if err != nil {
			t.Fatalf("%s --on %q: %v", tc.shape, tc.on, err)
		}
		want := ""
		if tc.want != "" {
			want = "    on:\n" + triggerBlocks[tc.want]
		}
		if got != want {
			t.Errorf("%s --on %q (explicit=%v) wrote %q; want the %q block",
				tc.shape, tc.on, tc.explicit, got, tc.want)
		}
	}
}

func TestUnknownTriggerNamesEveryChoice(t *testing.T) {
	shape, _ := builtinShapeByName("minimal")
	_, err := resolveTrigger(shape, []string{"on_merge"}, true)
	if err == nil {
		t.Fatal("accepted an unknown trigger")
	}
	for _, event := range triggerEventNames {
		if !strings.Contains(err.Error(), event) {
			t.Errorf("rejection does not offer %q: %v", event, err)
		}
	}
}

func TestScaffoldsNameOnlyRealSDKSymbols(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "sparkwing", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					declared[decl.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						declared[spec.Name.Name] = true
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							declared[name.Name] = true
						}
					}
				}
			}
		}
	}
	for _, shape := range builtinShapes {
		t.Run(shape.Name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "job.go", renderBuiltinTemplate("sample", "", shape.src), 0)
			if err != nil {
				t.Fatal(err)
			}
			used := 0
			ast.Inspect(file, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if qualifier, ok := selector.X.(*ast.Ident); ok && qualifier.Name == "sw" {
					used++
					if !declared[selector.Sel.Name] {
						t.Errorf("sw.%s is not declared in the SDK", selector.Sel.Name)
					}
				}
				return true
			})
			if used == 0 {
				t.Fatal("the scaffold uses no SDK symbol")
			}
		})
	}
}

func TestOnAcceptsSeveralTriggers(t *testing.T) {
	shape, _ := builtinShapeByName("minimal")
	for _, form := range [][]string{
		{"push,pull_request"},
		{"push", "pull_request"},
		{" push , pull_request "},
		{"push", "pull_request", "push"},
	} {
		got, err := resolveTrigger(shape, parseOnFlag(form), true)
		if err != nil {
			t.Fatalf("--on %v: %v", form, err)
		}
		if n := strings.Count(got, "    on:\n"); n != 1 {
			t.Errorf("--on %v produced %d `on:` keys; a pipeline entry has one", form, n)
		}
		for _, want := range []string{"push: {}", "pull_request: {}"} {
			if !strings.Contains(got, want) {
				t.Errorf("--on %v did not declare %q:\n%s", form, want, got)
			}
		}
		if events := triggerEvents(got); len(events) != 2 {
			t.Errorf("--on %v reported events %v; want both", form, events)
		}
	}
}

func TestManualCannotBeCombined(t *testing.T) {
	shape, _ := builtinShapeByName("minimal")
	_, err := resolveTrigger(shape, parseOnFlag([]string{"push,manual"}), true)
	if err == nil {
		t.Fatal("accepted --on push,manual")
	}
	for _, want := range []string{"manual", "push"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("rejection does not name %q: %v", want, err)
		}
	}

	got, err := resolveTrigger(shape, parseOnFlag([]string{"manual"}), true)
	if err != nil || got != "" {
		t.Errorf("--on manual alone = (%q, %v); want no trigger", got, err)
	}
}

func TestMultiTriggerYAMLParses(t *testing.T) {
	shape, _ := builtinShapeByName("minimal")
	block, err := resolveTrigger(shape, parseOnFlag([]string{"push,pull_request,schedule"}), true)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, projectconfig.Filename)
	if err := os.WriteFile(path, []byte("pipelines: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := addPipeline(dir, "sample", false, block); err != nil {
		t.Fatal(err)
	}
	cfg, err := projectconfig.Load(path)
	if err != nil {
		t.Fatalf("multi-trigger entry does not parse: %v\n%s", err, block)
	}
	on := cfg.Registry().Pipelines[0].On
	if on.Push == nil || on.PullRequest == nil || len(on.Schedule) == 0 {
		t.Errorf("decoded %+v; want all three declared", on)
	}
}

func TestAppendPipelinesYAML_PreservesOtherSections(t *testing.T) {
	for _, tail := range []string{
		"sparks:\n  - name: tools\n    source: example.com/tools\n    version: v1.0.0\n",
		"defaults: {}\n",
	} {
		t.Run(strings.Split(tail, ":")[0], func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, projectconfig.Filename)
			body := "# project comment\npipelines:\n  - name: existing\n    entrypoint: Existing\n" + tail
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := addPipeline(dir, "sample", true, "    on:\n      pre_commit: {}\n"); err != nil {
				t.Fatal(err)
			}
			cfg, err := projectconfig.Load(path)
			if err != nil {
				t.Fatalf("scaffolded config does not parse: %v", err)
			}
			if len(cfg.Registry().Pipelines) != 2 || cfg.Registry().Pipelines[0].Name != "existing" || cfg.Registry().Pipelines[1].Name != "sample" || !cfg.Registry().Pipelines[1].Hidden || cfg.Registry().Pipelines[1].On.PreHook == nil {
				t.Fatalf("pipelines = %+v", cfg.Registry().Pipelines)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(after), "# project comment") || !strings.Contains(string(after), tail) {
				t.Fatalf("lost existing config: %s", after)
			}
		})
	}
}

func TestOnDeclaresTheGitHooksBootstrapCanArm(t *testing.T) {
	shape, ok := builtinShapeByName("minimal")
	if !ok {
		t.Fatal("minimal shape is gone")
	}
	for _, tc := range []struct{ event, hook string }{
		{"pre_commit", "pre-commit"},
		{"pre_push", "pre-push"},
		{"post_commit", "post-commit"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, projectconfig.Filename), []byte("pipelines: []\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			trigger, err := resolveTrigger(shape, []string{tc.event}, true)
			if err != nil {
				t.Fatalf("--on %s: %v", tc.event, err)
			}
			if err := addPipeline(dir, "gate", false, trigger); err != nil {
				t.Fatal(err)
			}
			declared, err := declaredHooks(dir)
			if err != nil {
				t.Fatalf("declaredHooks: %v", err)
			}
			if pipes := declared[tc.hook]; len(pipes) != 1 || pipes[0] != "gate" {
				t.Errorf("--on %s declared %v; want the %s hook to run the scaffolded pipeline", tc.event, declared, tc.hook)
			}
			if events := triggerEvents(trigger); len(events) != 1 || events[0] != tc.event {
				t.Errorf("triggerEvents = %v, want [%s]", events, tc.event)
			}
		})
	}
}

func TestGateArmingHint_SaysNothingRefusesACommitUntilTheHookIsArmed(t *testing.T) {
	got, ok := gateArmingHint([]string{"pre_commit"})
	if !ok {
		t.Fatal("a scaffolded pre_commit trigger printed no arming hint")
	}
	for _, want := range []string{"sparkwing pipeline hooks install", "refuse"} {
		if !strings.Contains(got, want) {
			t.Errorf("hint = %q, want it to mention %q", got, want)
		}
	}
}

func TestGateArmingHint_NamesTheInstallForANotifierWithoutPromisingARefusal(t *testing.T) {
	got, ok := gateArmingHint([]string{"post_commit"})
	if !ok {
		t.Fatal("a scaffolded post_commit trigger printed no arming hint")
	}
	if !strings.Contains(got, "sparkwing pipeline hooks install") {
		t.Errorf("hint = %q, want the install command", got)
	}
	if strings.Contains(got, "refuse") {
		t.Errorf("hint = %q, want no refusal promise: post-commit runs after the commit lands", got)
	}
}

func TestGateArmingHint_QuietWhenNoGitHookIsDeclared(t *testing.T) {
	if got, ok := gateArmingHint([]string{"push", "schedule"}); ok {
		t.Errorf("hint = %q, want none: neither trigger installs a git hook", got)
	}
}

func TestScaffoldRollsBackJobWhenConfigCannotBeUpdated(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"jobs", projectconfig.Filename} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "jobs", "sample.go")
	err := scaffoldGoFromTemplate(lockProject(t, dir), file, "sample", "", minimalTemplate, nil)
	if err == nil {
		t.Fatal("a config that cannot be written returned success")
	}
	if _, statErr := os.Stat(file); !os.IsNotExist(statErr) {
		t.Fatalf("orphan job remains: %v", statErr)
	}
}

func TestScaffoldModuleName_IsAValidModulePath(t *testing.T) {
	for dir, want := range map[string]string{
		"my repo":   "my-repo-pipelines",
		"api":       "api-pipelines",
		".hidden!":  "hidden-pipelines",
		"  ":        "sparkwing-pipelines",
		"svc_v2.go": "svc_v2.go-pipelines",
		"CON.foo":   "CON-foo-pipelines",
		"foo~1.bar": "foo~1-bar-pipelines",
	} {
		got := scaffoldModuleName(dir)
		if got != want {
			t.Errorf("scaffoldModuleName(%q) = %q, want %q", dir, got, want)
		}
		if err := module.CheckImportPath(got); err != nil {
			t.Errorf("scaffoldModuleName(%q) = %q is not a valid module path: %v", dir, got, err)
		}
	}
}

func TestFinishScaffold_FailsWhenGoModTidyFails(t *testing.T) {
	if !goOnPath() {
		testenv.Unavailable(t, "go is not on PATH; install the Go toolchain")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("not a go.mod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := finishScaffold(t.Context(), lockProject(t, dir), pipelineFiles{file: filepath.Join(dir, "jobs", "sample.go")}, "sample", "pretty")
	if err == nil || !strings.Contains(err.Error(), "go mod tidy") {
		t.Fatalf("finishScaffold = %v, want the go mod tidy failure", err)
	}
}

func TestScaffoldGoPipelineStartsAMissingConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	inv := clisurface.Invocation{Flags: map[string][]string{"pipeline": {"demo"}}}
	if _, err := scaffoldGoPipeline(lockProject(t, dir), true, builtinShape{src: minimalTemplate}, "", inv); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, projectconfig.Filename))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := projectconfig.Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Pipelines) != 1 || cfg.Pipelines[0].Name != "demo" {
		t.Fatalf("pipelines = %+v, want demo", cfg.Pipelines)
	}
	if _, err := os.Stat(filepath.Join(dir, "jobs", "demo.go")); err != nil {
		t.Fatal(err)
	}
}

func addPipeline(dir, name string, hidden bool, trigger string) error {
	path := filepath.Join(dir, projectconfig.Filename)
	existing, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	body, err := appendPipelineYAML(existing, name, hidden, trigger)
	if err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o644)
}

func TestAppendPipelinesRefusesProjectConnections(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, projectconfig.Filename)
	body := []byte("profiles: {}\n")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := addPipeline(dir, "build", false, ""); err == nil {
		t.Fatal("project connections accepted")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(body) {
		t.Fatal("invalid project file changed")
	}
}

func TestInitialProjectUsesExplicitEmptyPipelines(t *testing.T) {
	cfg, err := projectconfig.Parse([]byte(renderInitPipelinesYAML()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Pipelines == nil || len(cfg.Pipelines) != 0 {
		t.Fatal("initial registry must be explicitly empty")
	}
}

func TestPipelineNewTypeScriptRejectsPathNames(t *testing.T) {
	for _, name := range []string{"../outside", "nested/name", `..\outside`, "/absolute"} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			t.Chdir(repo)
			err := runSparkwing([]string{"pipeline", "new", "--pipeline", name, "--template", "typescript"})
			if err == nil || !strings.Contains(err.Error(), "invalid character") {
				t.Fatalf("path name error = %v", err)
			}
			files, err := os.ReadDir(repo)
			if err != nil || len(files) != 0 {
				t.Fatalf("rejected name changed the checkout: %v, %v", files, err)
			}
		})
	}
}

func TestPipelineNewTypeScriptUpdatesDeclaredEntry(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	fakeNPM(t, 0)
	dir := filepath.Join(repo, ".sparkwing")
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"main":"src/pipeline.ts","dependencies":{"@sparkwing/sdk":"0.67.0"}}`
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(dir, "src", "pipeline.ts")
	const original = "import { main } from '@sparkwing/sdk';\nawait main();\n"
	if err := os.WriteFile(entry, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	var commandErr error
	captureStdout(t, func() {
		commandErr = runSparkwing([]string{"pipeline", "new", "--pipeline", "hello", "--template", "typescript", "-o", "json"})
	})
	if commandErr != nil {
		t.Fatal(commandErr)
	}
	kept, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil || string(kept) != manifest {
		t.Fatalf("existing package.json changed: %q, %v", kept, err)
	}
	body, err := os.ReadFile(entry)
	if err != nil || !strings.HasPrefix(string(body), original) || !strings.Contains(string(body), `import "./../jobs/hello.ts";`) {
		t.Fatalf("declared entry = %q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "index.ts")); !os.IsNotExist(err) {
		t.Fatalf("unexpected default entry: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tsconfig.json")); !os.IsNotExist(err) {
		t.Fatalf("scaffold added a tsconfig.json to an existing package: %v", err)
	}
}

func TestPipelineNewTypeScriptNamesTheManifestItCannotUse(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	manifest := filepath.Join(repo, ".sparkwing", "package.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(`{"main":7,"dependencies":{"@sparkwing/sdk":"0.67.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runSparkwing([]string{"pipeline", "new", "--pipeline", "hello", "--template", "typescript", "-o", "json"})
	if err == nil || !strings.Contains(err.Error(), filepath.Join(".sparkwing", "package.json")) || !strings.Contains(err.Error(), "main") {
		t.Fatalf("pipeline new = %v, want the file and field to fix", err)
	}
}

func TestPipelineNewTypeScriptSaysWhyNPMDidNotStart(t *testing.T) {
	bin, _ := installFakeNPM(t, runtime.GOOS, 0)
	t.Chdir(bin)
	t.Setenv("PATH", ".")
	err := runSparkwing([]string{"pipeline", "new", "--pipeline", "hello", "--template", "typescript", "-o", "json"})
	if !errors.Is(err, exec.ErrDot) || !strings.Contains(err.Error(), "then run:\n  npm --prefix ") {
		t.Fatalf("pipeline new with npm refused by the PATH rules = %v, want that reason and the rerun command", err)
	}
}

func TestPipelineNewTypeScriptBootstrapsAndAddsPipelines(t *testing.T) {
	manifest, err := os.ReadFile(filepath.Join("..", "..", "sdk", "typescript", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var published struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &published); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	t.Chdir(repo)
	fakeNPM(t, 0)
	for _, name := range []string{"hello", "second"} {
		var commandErr error
		captureStdout(t, func() {
			commandErr = runSparkwing([]string{"pipeline", "new", "--pipeline", name, "--template", "typescript", "--short", "Say hello", "--on", "push", "-o", "json"})
		})
		if commandErr != nil {
			t.Fatal(commandErr)
		}
	}
	dir := filepath.Join(repo, ".sparkwing")
	ts, err := pipelineentry.IsTypeScript(dir)
	if err != nil || !ts {
		t.Fatalf("scaffold is not TypeScript: %v", err)
	}
	pin, err := engine.ReadPin(dir, engineid.TypeScriptSDK)
	if err != nil {
		t.Fatalf("scaffold SDK pin: %v", err)
	}
	if pin.Version != published.Version {
		t.Fatalf("TypeScript scaffold pins %s, want its published SDK %s", pin.Version, published.Version)
	}
	cfg, err := projectconfig.Load(filepath.Join(dir, "sparkwing.yaml"))
	if err != nil || len(cfg.Pipelines) != 2 {
		t.Fatalf("scaffold config: %+v: %v", cfg, err)
	}
	for _, p := range cfg.Pipelines {
		if p.Entrypoint != kebabToPascal(p.Name) || p.On.Push == nil {
			t.Fatalf("pipeline declaration: %+v", p)
		}
	}
	for _, filename := range []string{"jobs/hello.ts", "jobs/second.ts"} {
		body, err := os.ReadFile(filepath.Join(dir, filename))
		if err != nil || !strings.Contains(string(body), "Say hello") {
			t.Fatalf("pipeline source: %s: %v", body, err)
		}
		assertTypeScriptDocsPointer(t, filename, string(body))
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); !os.IsNotExist(err) {
		t.Fatalf("TypeScript scaffold wrote a Go module: %v", err)
	}
	assertTypeScriptCheckable(t, dir)
}

// safety: `pipeline upgrade` runs `tsc --noEmit` from the project's own dependencies,
// so a bootstrapped project needs both a tsconfig and a locked compiler.
func assertTypeScriptCheckable(t *testing.T, dir string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "tsconfig.json"))
	if err != nil {
		t.Fatalf("TypeScript scaffold wrote no tsconfig.json: %v", err)
	}
	var config struct {
		CompilerOptions map[string]any `json:"compilerOptions"`
		Include         []string       `json:"include"`
	}
	if err := json.Unmarshal(body, &config); err != nil {
		t.Fatalf("tsconfig.json: %v", err)
	}
	for option, want := range map[string]any{"module": "NodeNext", "moduleResolution": "NodeNext", "strict": true, "noEmit": true, "allowImportingTsExtensions": true, "erasableSyntaxOnly": true} {
		if config.CompilerOptions[option] != want {
			t.Errorf("tsconfig %s = %v, want %v", option, config.CompilerOptions[option], want)
		}
	}
	if !slices.Contains(config.Include, "**/*.ts") {
		t.Errorf("tsconfig include %v misses the pipeline sources", config.Include)
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(manifest, &pkg); err != nil || pkg.DevDependencies["typescript"] == "" {
		t.Fatalf("package.json declares no TypeScript compiler: %s: %v", manifest, err)
	}
}

func TestPipelineNewTypeScriptKeepsExistingTSConfig(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	fakeNPM(t, 0)
	dir := filepath.Join(repo, ".sparkwing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const existing = `{"compilerOptions":{"strict":false}}`
	if err := os.WriteFile(filepath.Join(dir, "tsconfig.json"), []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	var commandErr error
	captureStdout(t, func() {
		commandErr = runSparkwing([]string{"pipeline", "new", "--pipeline", "hello", "--template", "typescript", "-o", "json"})
	})
	if commandErr != nil {
		t.Fatal(commandErr)
	}
	body, err := os.ReadFile(filepath.Join(dir, "tsconfig.json"))
	if err != nil || string(body) != existing {
		t.Fatalf("existing tsconfig.json changed: %q, %v", body, err)
	}
}

func TestPipelineNewMergeQueueTypeScriptPointsAtTheTypeScriptDocs(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	fakeNPM(t, 0)
	var commandErr error
	captureStdout(t, func() {
		commandErr = runSparkwing([]string{"pipeline", "new", "--pipeline", "land", "--template", "merge-queue-typescript", "-o", "json"})
	})
	if commandErr != nil {
		t.Fatal(commandErr)
	}
	body, err := os.ReadFile(filepath.Join(repo, ".sparkwing", "jobs", "land.ts"))
	if err != nil {
		t.Fatal(err)
	}
	assertTypeScriptDocsPointer(t, "jobs/land.ts", string(body))
}

// safety: an agent reads the scaffold before any docs, so the first lines must
// name where the TypeScript API is documented.
func assertTypeScriptDocsPointer(t *testing.T, filename, body string) {
	t.Helper()
	head := strings.Join(strings.SplitN(body, "\n", 4)[:3], "\n")
	for _, want := range []string{"sparkwing docs read --topic sdk", "sparkwing docs read --topic sdk-typescript-reference"} {
		if !strings.Contains(head, want) {
			t.Errorf("%s does not open with %q:\n%s", filename, want, head)
		}
	}
}

func TestPipelineNewUnknownTemplateLeavesCheckoutUntouched(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SPARKWING_HOME", t.TempDir())
	err := runSparkwing([]string{"pipeline", "new", "--pipeline", "bad", "--template", "not-a-template", "-o", "json"})
	if err == nil || !strings.Contains(err.Error(), "unknown shape") || !strings.Contains(err.Error(), "minimal") || !strings.Contains(err.Error(), "typescript") {
		t.Fatalf("unknown template lost its choices: %v", err)
	}
	entries, err := os.ReadDir(repo)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected template changed the checkout: %v, %v", entries, err)
	}
	if err := runSparkwing([]string{"pipeline", "new", "--pipeline", "bad", "--template", "minimal", "-o", "json"}); err != nil {
		t.Fatal(err)
	}
	_, cfg, err := projectconfig.Discover(repo)
	if err != nil || cfg == nil || len(cfg.Pipelines) != 1 || cfg.Pipelines[0].Name != "bad" {
		t.Fatalf("corrected template did not scaffold its pipeline: %+v, %v", cfg, err)
	}
}

func TestBuiltinShapesRenderGofmtClean(t *testing.T) {
	for _, shape := range builtinShapes {
		rendered := renderBuiltinTemplate("sample-report", "", shape.src)
		formatted, err := format.Source([]byte(rendered))
		if err != nil {
			t.Fatalf("%s: gofmt: %v", shape.Name, err)
		}
		if string(formatted) != rendered {
			t.Errorf("%s is not gofmt-clean; gofmt writes:\n%s", shape.Name, formatted)
		}
	}
}

func TestBuiltinShapesNameOnlyRealRunContextFields(t *testing.T) {
	field := regexp.MustCompile(`\brun\.([A-Z][A-Za-z]*)`)
	runContext := reflect.TypeFor[sparkwing.RunContext]()
	for _, shape := range builtinShapes {
		rendered := renderBuiltinTemplate("sample", "", shape.src)
		for _, m := range field.FindAllStringSubmatch(rendered, -1) {
			if _, ok := runContext.FieldByName(m[1]); !ok {
				t.Errorf("%s names run.%s, which RunContext does not have", shape.Name, m[1])
			}
		}
	}
}

func TestGitHubTriggersPointAtTheGitHubApp(t *testing.T) {
	for _, event := range []string{"push", "pull_request"} {
		hint, ok := githubTriggerHint([]string{event})
		if !ok {
			t.Fatalf("a scaffolded %s trigger printed no delivery hint", event)
		}
		for name, text := range map[string]string{"hint": hint, "yaml": triggerBlocks[event]} {
			if !strings.Contains(text, "GitHub App") || strings.Contains(text, "webhook") {
				t.Errorf("%s %s = %q, want the GitHub App, the only delivery path", event, name, text)
			}
			if !strings.Contains(text, "enable runs") && !strings.Contains(text, "runs are enabled") {
				t.Errorf("%s %s = %q, want it to say that runs must be enabled too", event, name, text)
			}
			if strings.Contains(text, "paths:") {
				t.Errorf("%s %s suggests a path filter, which makes the GitHub App skip the pipeline", event, name)
			}
		}
	}
	if hint, ok := githubTriggerHint([]string{"schedule"}); ok {
		t.Errorf("a schedule trigger printed %q", hint)
	}
}

func TestRefusedPipelineNewLeavesTheProjectUntouched(t *testing.T) {
	config := projectconfig.Filename
	for _, test := range []struct {
		name, template, on, want string
		files                    map[string]string
	}{
		{"bad trigger in a new Go project", "minimal", "pushh", "unknown trigger", nil},
		{"invalid config, Go", "minimal", "push", "invalid YAML", map[string]string{config: "pipelines: {bad\n"}},
		{"invalid config, TypeScript", "typescript", "push", "invalid YAML", map[string]string{config: "pipelines: {bad\n"}},
		{"empty config, Go", "minimal", "push", "not a mapping", map[string]string{config: ""}},
		{"empty config, TypeScript", "typescript", "push", "not a mapping", map[string]string{config: ""}},
		{"existing job file, Go", "minimal", "push", "refusing to overwrite", map[string]string{"jobs/demo.go": "package jobs\n"}},
		{"existing job file, TypeScript", "typescript", "push", "refusing to overwrite", map[string]string{"jobs/demo.ts": "export {};\n"}},
		{"invalid package.json, Go", "minimal", "push", "package.json: invalid", map[string]string{"package.json": "{]"}},
		{"invalid package.json, TypeScript", "typescript", "push", "package.json: invalid", map[string]string{"package.json": "{]"}},
		{"package.json without the SDK", "typescript", "push", "does not depend on @sparkwing/sdk", map[string]string{"package.json": `{"main": "index.ts"}`}},
		{"package.json without main", "typescript", "push", "needs a main TypeScript entry", map[string]string{"package.json": `{"dependencies": {"@sparkwing/sdk": "1"}}`}},
		{"unreadable main entry", "typescript", "push", "src: ", map[string]string{"package.json": `{"main": "src", "dependencies": {"@sparkwing/sdk": "1"}}`, "src/a.ts": ""}},
		{"main entry in a missing folder", "typescript", "push", "src is missing", map[string]string{"package.json": `{"main": "src/index.ts", "dependencies": {"@sparkwing/sdk": "1"}}`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := t.TempDir()
			t.Chdir(repo)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("SPARKWING_HOME", t.TempDir())
			for name, body := range test.files {
				path := filepath.Join(".sparkwing", filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			before := projectTree(t, repo)
			err := runSparkwing([]string{"pipeline", "new", "--pipeline", "demo", "--template", test.template, "--on", test.on, "-o", "json"})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("pipeline new = %v, want %q", err, test.want)
			}
			if after := projectTree(t, repo); !reflect.DeepEqual(after, before) {
				t.Errorf("refused command left %q, want %q", after, before)
			}
		})
	}
}

func projectTree(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			tree[path] = "directory"
			return err
		}
		body, err := os.ReadFile(path)
		tree[path] = "file: " + string(body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
