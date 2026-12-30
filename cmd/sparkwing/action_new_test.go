package main

import (
	"encoding/json"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/module"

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
	cases := []struct {
		template string
		src      string
	}{
		{"minimal", minimalTemplate},
		{"build-test-deploy", buildTestDeployTemplate},
		{"ci-pr-check", ciPRCheckTemplate},
		{"release", releaseTemplate},
		{"scheduled-report", scheduledReportTemplate},
		{"merge-queue", mergeQueueTemplate},
	}
	for _, tc := range cases {
		t.Run(tc.template, func(t *testing.T) {
			rendered := renderBuiltinTemplate("sample-report", "", tc.src)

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
				t.Fatalf("template %q is not lint-clean: %+v", tc.template, findings)
			}
		})
	}
}

func TestShapesNamedForAnEventCarryItsTrigger(t *testing.T) {
	cases := []struct {
		shape   string
		trigger string
		check   func(*testing.T, pipelines.Triggers)
	}{
		{"ci-pr-check", triggerBlocks["pull_request"], func(t *testing.T, tr pipelines.Triggers) {
			if tr.PullRequest == nil {
				t.Error("ci-pr-check declares no pull_request trigger; the shape is named for the event it does not fire on")
			}
			if len(tr.PullRequest.Branches) > 0 {
				t.Errorf("pull_request pins branches %v; shapes must be correct in a repo that uses any branch name", tr.PullRequest.Branches)
			}
		}},
		{"scheduled-report", triggerBlocks["schedule"], func(t *testing.T, tr pipelines.Triggers) {
			if len(tr.Schedule) == 0 {
				t.Fatal("scheduled-report declares no schedule; its help says it prints one")
			}
			if tr.Schedule[0].Where != pipelines.ScheduleWhereLocal {
				t.Errorf("scaffolded schedule declares where %q; the scaffold must arm on the host it is created on", tr.Schedule[0].Where)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.shape, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, projectconfig.Filename)
			if err := os.WriteFile(path, []byte("pipelines: []\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := appendPipelinesYAML(lockProject(t, dir), "sample", "Sample", false, "    on:\n"+tc.trigger); err != nil {
				t.Fatal(err)
			}
			cfg, err := projectconfig.Load(path)
			if err != nil {
				t.Fatalf("scaffolded config does not parse: %v", err)
			}
			if len(cfg.Registry().Pipelines) != 1 {
				t.Fatalf("got %d pipelines, want 1", len(cfg.Registry().Pipelines))
			}
			if reflect.DeepEqual(cfg.Registry().Pipelines[0].On, pipelines.Triggers{}) {
				t.Fatal("entry has no triggers at all")
			}
			tc.check(t, cfg.Registry().Pipelines[0].On)
		})
	}
}

func TestShapesWithoutAnEventStayManual(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, projectconfig.Filename)
	if err := os.WriteFile(path, []byte("pipelines: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := appendPipelinesYAML(lockProject(t, dir), "sample", "Sample", false, ""); err != nil {
		t.Fatal(err)
	}
	cfg, err := projectconfig.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Registry().Pipelines[0].On, pipelines.Triggers{}) {
		t.Errorf("structural shape declared triggers %+v", cfg.Registry().Pipelines[0].On)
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
			if err := appendPipelinesYAML(lockProject(t, dir), "sample", "Sample", false, body); err != nil {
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
	sdk := filepath.Join(root, "sparkwing")
	entries, err := os.ReadDir(sdk)
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(sdk, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	sdkSrc := src.String()

	ref := regexp.MustCompile(`\bsw\.([A-Z][a-z0-9]+(?:[A-Z][a-z0-9]*)+)\b`)

	generated := map[string]bool{"Sample": true, "SampleJob": true, "Context": true}
	for _, shape := range builtinShapes {
		rendered := renderBuiltinTemplate("sample", "", shape.src)
		for _, m := range ref.FindAllStringSubmatch(rendered, -1) {
			symbol := m[1]
			if generated[symbol] || strings.HasPrefix(symbol, "Sample") {
				continue
			}
			if !strings.Contains(sdkSrc, symbol) {
				t.Errorf("%s names %s, which does not exist in the SDK", shape.Name, symbol)
			}
		}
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
	if err := appendPipelinesYAML(lockProject(t, dir), "sample", "Sample", false, block); err != nil {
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
			if err := appendPipelinesYAML(lockProject(t, dir), "sample", "Sample", true, "    on:\n      pre_commit: {}\n"); err != nil {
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
			if err := appendPipelinesYAML(lockProject(t, dir), "gate", "Gate", false, trigger); err != nil {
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
	if err := os.Mkdir(filepath.Join(dir, "jobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := scaffoldGoFromTemplate(lockProject(t, dir), "sample", false, "", minimalTemplate, "")
	if err == nil {
		t.Fatal("missing config returned success")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "jobs", "sample.go")); !os.IsNotExist(statErr) {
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

func TestAppendPipelinesRefusesProjectConnections(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, projectconfig.Filename)
	body := []byte("profiles: {}\n")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := appendPipelinesYAML(lockProject(t, dir), "build", "Build", false, ""); err == nil {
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
