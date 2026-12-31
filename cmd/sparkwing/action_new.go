package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"

	"github.com/sparkwing-dev/sparkwing/pkg/color"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

func runPipelineNew(inv clisurface.Invocation) error {
	name := inv.Value("pipeline")
	template := inv.Value("template")
	if !inv.Has("template") {
		template = "minimal"
	}
	mode := inv.Output(color.IsInteractiveStdout())
	if err := validatePipelineName(name); err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	shape, typescript, err := resolveTemplate(template)
	if err != nil {
		return err
	}
	trigger, err := resolveTrigger(shape, parseOnFlag(inv.Flags["on"]), inv.Has("on"))
	if err != nil {
		return err
	}
	sparkwingDir, found := walkUpForSparkwing(cwd)
	if !found {
		sparkwingDir = filepath.Join(cwd, ".sparkwing")
	}
	// safety: go and npm run in their own process group, where Ctrl-C reaches them only through ctx.
	ctx, stop, raise := interruptContext()
	defer raise()
	defer stop()
	project, err := userconfig.LockProject(ctx, sparkwingDir)
	if err != nil {
		return err
	}
	// safety: the lock is held through dependency resolution, which edits go.mod, go.sum or package-lock.json.
	defer project.Unlock()
	var files pipelineFiles
	if typescript {
		files, err = scaffoldTypeScriptPipeline(project, found, trigger, inv)
	} else {
		files, err = scaffoldGoPipeline(project, found, shape, trigger, inv)
	}
	if err != nil {
		return err
	}
	if err := finishScaffold(ctx, project, files, name, mode); err != nil {
		return err
	}
	if mode == "pretty" && !inv.Has("template") {
		printExamplesHint()
	}
	return nil
}

type pipelineFiles struct {
	file         string
	bootstrapped bool
	trigger      string
}

func resolveTemplate(template string) (shape builtinShape, typescript bool, err error) {
	if template == "typescript" || template == "merge-queue-typescript" {
		return builtinShape{}, true, nil
	}
	shape, ok := builtinShapeByName(template)
	if !ok {
		return builtinShape{}, false, fmt.Errorf("new: unknown shape %q -- pipeline new takes a shape, one of: %s\n"+
			"  a worked pipeline to read instead: %s",
			template, strings.Join(append(builtinShapeNames(), "typescript", "merge-queue-typescript"), ", "), followUpCommand("examples --example %s --body", template))
	}
	return shape, false, nil
}

func configWithPipeline(project *userconfig.LockedProject, starter, file, name string, hidden bool, trigger string) ([]byte, error) {
	if _, err := pipelineentry.IsTypeScript(project.Dir()); err != nil {
		return nil, fmt.Errorf("pipeline new: %w", err)
	}
	path := filepath.Join(project.Dir(), projectconfig.Filename)
	cfg, err := projectconfig.Load(path)
	if err != nil {
		return nil, fmt.Errorf("pipeline new: read project config: %w", err)
	}
	existing := []byte(starter)
	if cfg != nil {
		for _, p := range cfg.Pipelines {
			if p.Name == name {
				return nil, fmt.Errorf("pipeline %q already exists in sparkwing.yaml (entrypoint %q)", name, p.Entrypoint)
			}
		}
		if existing, err = os.ReadFile(path); err != nil {
			return nil, err
		}
	}
	// #nosec G703 -- the pipeline name is validated as kebab-case before scaffolding in the selected project
	if _, err := os.Stat(file); err == nil {
		return nil, fmt.Errorf("refusing to overwrite %s\n  pick a different --pipeline, or delete the file first if you want to regenerate", file)
	}
	return appendPipelineYAML(existing, name, hidden, trigger)
}

func scaffoldGoPipeline(project *userconfig.LockedProject, found bool, shape builtinShape, trigger string, inv clisurface.Invocation) (pipelineFiles, error) {
	name, hidden := inv.Value("pipeline"), inv.Bool("hidden")
	file := filepath.Join(project.Dir(), "jobs", goJobFilename(name))
	config, err := configWithPipeline(project, renderInitPipelinesYAML(), file, name, hidden, trigger)
	if err != nil {
		return pipelineFiles{}, err
	}
	if !found {
		if err := bootstrapDotSparkwing(project); err != nil {
			return pipelineFiles{}, err
		}
	}

	if hint := goInstallHint(); hint != "" {
		fmt.Fprintln(os.Stderr, "warning: Go is not on PATH. Scaffolding will succeed but `"+followUpCommand("run %s", name)+"` will fail until Go is installed.")
		fmt.Fprintln(os.Stderr, "  "+hint)
		fmt.Fprintln(os.Stderr)
	}

	if err := scaffoldGoFromTemplate(project, file, name, inv.Value("short"), shape.src, config); err != nil {
		return pipelineFiles{}, err
	}
	return pipelineFiles{file, !found, trigger}, nil
}

func printExamplesHint() {
	list, err := exampleCatalog()
	if err != nil || len(list) == 0 {
		return
	}
	fmt.Println()
	fmt.Printf("%s scaffolded the %s shape -- the bodies are placeholders to replace.\n",
		color.Dim("note:"), color.Bold("minimal"))
	fmt.Printf("      %d worked pipelines exist to read for how a real one is built:\n", len(list))
	printAlignedSteps([]InfoNextStep{
		{Command: followUpCommand("docs search --search <what you are doing>"), Purpose: "usually the fastest way in"},
		{Command: followUpCommand("examples --example <name> --body"), Purpose: "read one in full"},
	})
}

func validatePipelineName(name string) error {
	if name == "" {
		return errors.New("--pipeline must not be empty")
	}
	if strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") {
		return fmt.Errorf("--pipeline %q must not start or end with '-'", name)
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
			if i == 0 {
				return fmt.Errorf("--pipeline %q must start with a letter", name)
			}
		case r == '-':
			if i > 0 && name[i-1] == '-' {
				return fmt.Errorf("--pipeline %q must not contain '--'", name)
			}
		default:
			return fmt.Errorf("--pipeline %q has an invalid character %q; use a-z, 0-9 and single hyphens", name, r)
		}
	}
	return nil
}

func kebabToPascal(name string) string {
	var b strings.Builder
	capitalize := true
	for _, r := range name {
		if r == '-' {
			capitalize = true
			continue
		}
		if capitalize {
			b.WriteRune(unicode.ToUpper(r))
			capitalize = false
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func kebabToSnake(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}

var goReservedTrailingTokens = map[string]bool{
	"test": true,
	"aix":  true, "android": true, "darwin": true, "dragonfly": true,
	"freebsd": true, "hurd": true, "illumos": true, "ios": true,
	"js": true, "linux": true, "nacl": true, "netbsd": true,
	"openbsd": true, "plan9": true, "solaris": true, "wasip1": true,
	"windows": true, "zos": true,
	"386": true, "amd64": true, "amd64p32": true, "arm": true,
	"arm64": true, "arm64be": true, "armbe": true, "loong64": true,
	"mips": true, "mips64": true, "mips64le": true, "mips64p32": true,
	"mips64p32le": true, "mipsle": true, "ppc": true, "ppc64": true,
	"ppc64le": true, "riscv": true, "riscv64": true, "s390": true,
	"s390x": true, "sparc": true, "sparc64": true, "wasm": true,
}

func goJobFilename(name string) string {
	snake := kebabToSnake(name)
	if strings.HasPrefix(snake, "_") || strings.HasPrefix(snake, ".") {
		snake = "pipeline_" + snake
	}
	if parts := strings.Split(snake, "_"); len(parts) >= 2 {
		last := parts[len(parts)-1]
		if goReservedTrailingTokens[last] {
			snake += "_pipeline"
		}
	}
	return snake + ".go"
}

type builtinShape struct {
	Name string

	Nodes int

	Structure string

	DefaultOn string
	src       string
}

func builtinShapeByName(name string) (builtinShape, bool) {
	for _, s := range builtinShapes {
		if s.Name == name {
			return s, true
		}
	}
	return builtinShape{}, false
}

var builtinShapes = []builtinShape{
	{"minimal", 1, "stubbed Run -- the smallest thing that runs", "", minimalTemplate},
	{"build-test-deploy", 3, "in a line", "", buildTestDeployTemplate},
	{"ci-pr-check", 3, "lint and test in parallel, converging on a gate", "pull_request", ciPRCheckTemplate},
	{"release", 3, "version bump, changelog, publish", "", releaseTemplate},
	{"scheduled-report", 5, "one collector fanning out to gatherers", "schedule", scheduledReportTemplate},
	{"merge-queue", 1, "serial merge, checks and unchanged-HEAD push", "", mergeQueueTemplate},
}

var triggerBlocks = map[string]string{
	"pull_request": `      # Fires on opened / synchronize / reopened. Add
      # ` + "`branches: [main]`" + ` to run only for pull requests into main.
      # Events arrive once the Sparkwing GitHub App is connected to this
      # repository and runs are enabled; see
      # ` + "`sparkwing docs read --topic github-app`" + `.
      pull_request: {}
`,
	"push": `      # Fires on any branch. Add ` + "`branches: [main]`" + ` to narrow it.
      # Events arrive once the Sparkwing GitHub App is connected to this
      # repository and runs are enabled; see
      # ` + "`sparkwing docs read --topic github-app`" + `.
      push: {}
`,
	"schedule": `      # Cron cadence, read in UTC. 09:00 daily. ` + "`where`" + ` is required
      # and has no default: ` + "`local`" + ` fires from a host you arm with
      # ` + "`sparkwing schedules install`" + `, ` + "`controller`" + ` from a controller. Add
      # tz, overlap, catch_up, args or a second named entry to the list.
      schedule:
        - cron: "0 9 * * *"
          where: local
`,
	"pre_commit": `      # Fires from this checkout's git pre-commit hook and can refuse
      # the commit. Scoped to fast local checks. Arm it with
      # ` + "`sparkwing pipeline hooks install`" + `.
      pre_commit: {}
`,
	"pre_push": `      # Fires from this checkout's git pre-push hook and can refuse the
      # push. Scoped to heavier checks like a full test suite. Arm it
      # with ` + "`sparkwing pipeline hooks install`" + `.
      pre_push: {}
`,
	"post_commit": `      # Fires from this checkout's git post-commit hook, after the
      # commit is recorded, so it never refuses one. Arm it with
      # ` + "`sparkwing pipeline hooks install`" + `.
      post_commit: {}
`,
	"manual": "",
}

var triggerEventNames = []string{"pull_request", "push", "schedule", "pre_commit", "pre_push", "post_commit", "manual"}

var hookEvents = []string{"pre_commit", "pre_push", "post_commit"}

const manualTrigger = "manual"

func parseOnFlag(values []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			part = strings.TrimSpace(part)
			if part == "" || seen[part] {
				continue
			}
			seen[part] = true
			out = append(out, part)
		}
	}
	return out
}

func resolveTrigger(shape builtinShape, on []string, explicit bool) (string, error) {
	events := []string{shape.DefaultOn}
	if explicit {
		events = on
	}
	var blocks []string
	for _, event := range events {
		if event == "" {
			continue
		}
		block, ok := triggerBlocks[event]
		if !ok {
			return "", fmt.Errorf("new: unknown trigger %q -- --on takes any of: %s\n"+
				"  combine them with a comma or by repeating --on\n"+
				"  every trigger type and its fields: %s",
				event, strings.Join(triggerEventNames, ", "), followUpCommand(`docs search --search "on: trigger"`))
		}
		if event == manualTrigger {
			if len(events) > 1 {
				return "", fmt.Errorf("new: --on %s cannot be combined with %s -- "+
					"manual means no trigger at all\n"+
					"  drop it to declare the others, or pass it alone to declare none",
					manualTrigger, strings.Join(without(events, manualTrigger), ", "))
			}
			continue
		}
		blocks = append(blocks, block)
	}
	if len(blocks) == 0 {
		return "", nil
	}
	return "    on:\n" + strings.Join(blocks, ""), nil
}

func without(list []string, drop string) []string {
	var out []string
	for _, v := range list {
		if v != drop {
			out = append(out, v)
		}
	}
	return out
}

func renderBuiltinTemplate(name, short, tmpl string) string {
	if short == "" {
		short = "one-line description of " + name
	}
	return strings.NewReplacer(
		"{{QUEUE_SCRIPT}}", strconv.Quote(mergeQueueScript),
		"{{STRUCT}}", kebabToPascal(name),
		"{{NAME}}", name,
		"{{SHORTLIT}}", strconv.Quote(short),
	).Replace(tmpl)
}

func scaffoldGoFromTemplate(project *userconfig.LockedProject, file, name, short, tmpl string, config []byte) error {
	body := renderBuiltinTemplate(name, short, tmpl)
	// #nosec G703 -- the pipeline name is validated as kebab-case before scaffolding in the selected project
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(project.Dir(), projectconfig.Filename), config, 0o644); err != nil {
		// #nosec G703 -- rollback removes the validated pipeline filename this scaffold just wrote
		return errors.Join(err, os.Remove(file))
	}
	return nil
}

func finishScaffold(ctx context.Context, project *userconfig.LockedProject, files pipelineFiles, name, mode string) error {
	sparkwingDir, file, bootstrapped, trigger := project.Dir(), files.file, files.bootstrapped, files.trigger
	typescript, err := pipelineentry.IsTypeScript(sparkwingDir)
	if err != nil {
		return err
	}
	ignored := "sparkwing-pipeline"
	if typescript {
		ignored = "node_modules/"
	}
	if err := ensureGitignoreEntry(project, ignored); err != nil {
		fmt.Fprintf(os.Stderr, "pipeline new: note: could not update .sparkwing/.gitignore; add %s to an ignore file: %v\n", ignored, err)
	}
	tidied := false
	if typescript {
		if err := lockTypeScriptSkeleton(ctx, project); err != nil {
			return err
		}
	} else {
		tidied, err = tidySkeleton(ctx, project)
		if err != nil {
			return err
		}
	}
	if mode == "json" {
		return json.NewEncoder(os.Stdout).Encode(struct {
			Pipeline string `json:"pipeline"`
			Path     string `json:"path"`
		}{name, file})
	}
	if mode == "plain" {
		_, err := fmt.Fprintln(os.Stdout, name)
		return err
	}
	rel, err := filepath.Rel(filepath.Dir(sparkwingDir), file)
	if err != nil {
		rel = file
	}
	if bootstrapped {
		fmt.Println()
	}
	fmt.Printf("%s Creating new pipeline\n", color.Cyan("==>"))
	fmt.Printf("  %s %s\n", color.Green("+"), rel)
	fmt.Printf("  %s added %q entry to .sparkwing/sparkwing.yaml\n", color.Green("+"), name)

	if events := triggerEvents(trigger); len(events) > 0 {
		fmt.Printf("  %s declared %s in sparkwing.yaml\n",
			color.Green("+"), color.Bold(strings.Join(events, " + ")+" trigger"))

		if slices.Contains(events, "schedule") {
			fmt.Printf("    %s\n", color.Dim("schedule: arm it on this host with `"+followUpCommand("schedules install")+"`"))
		}
		if hint, ok := githubTriggerHint(events); ok {
			fmt.Printf("    %s\n", color.Dim(hint))
		}
		if hint, ok := gateArmingHint(events); ok {
			fmt.Printf("    %s\n", color.Dim(hint))
		}
	}
	if tidied {
		fmt.Printf("  %s %s\n", color.Green("+"), color.Dim("resolved dependencies (go mod tidy)"))
	}
	if typescript {
		fmt.Printf("  %s %s\n", color.Green("+"), color.Dim("resolved dependencies into .sparkwing/package-lock.json"))
	}
	fmt.Println()
	fmt.Println(color.Bold("TIPS"))
	tips := []InfoNextStep{
		{Command: followUpCommand("run %s", name), Purpose: "run it"},
		{Command: followUpCommand("docs read --topic sdk"), Purpose: "SDK reference for editing the stub"},
	}

	if len(triggerEvents(trigger)) == 0 {
		tips = append(tips, InfoNextStep{
			Command: followUpCommand(`docs search --search "on: trigger"`),
			Purpose: "fire it on push / pull request / schedule instead of by hand",
		})
	} else {
		tips = append(tips, InfoNextStep{
			Command: followUpCommand(`docs search --search "on: trigger"`),
			Purpose: "the other trigger types, and the fields this one takes",
		})
	}
	tips = append(tips,
		InfoNextStep{Command: followUpCommand("docs read --topic pipelines"), Purpose: "sparkwing.yaml + DAG concepts"},
		InfoNextStep{Command: followUpCommand("dashboard open"), Purpose: "see runs in local dashboard"},
	)
	printAlignedSteps(tips)
	return nil
}

func githubTriggerHint(events []string) (string, bool) {
	if !slices.Contains(events, "push") && !slices.Contains(events, "pull_request") {
		return "", false
	}
	return "not yet live: connect the Sparkwing GitHub App to this repository, then enable runs for it under Team → GitHub; see `" + followUpCommand("docs read --topic github-app") + "`", true
}

// gateArmingHint reports what a scaffolded git-hook trigger still needs. The
// scaffold declares the hook and never writes it, because arming a gate the
// pipeline has not passed turns every commit in the checkout into a failure.
func gateArmingHint(events []string) (string, bool) {
	declaresHook := false
	for _, event := range hookEvents {
		if slices.Contains(events, event) {
			declaresHook = true
			break
		}
	}
	if !declaresHook {
		return "", false
	}
	if slices.Contains(events, "pre_commit") {
		return "declared, not armed: nothing here refuses a commit until `" + followUpCommand("pipeline hooks install") + "` writes the hook", true
	}
	if slices.Contains(events, "pre_push") {
		return "declared, not armed: nothing here refuses a push until `" + followUpCommand("pipeline hooks install") + "` writes the hook", true
	}
	return "declared, not armed: arm it in this checkout with `" + followUpCommand("pipeline hooks install") + "`", true
}

const minimalTemplate = `package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// {{STRUCT}} is a sparkwing pipeline. See ` + "`sparkwing docs read --topic sdk`" + ` for SDK helpers.
type {{STRUCT}} struct{ sw.Base }

func (p {{STRUCT}}) ShortHelp() string { return {{SHORTLIT}} }

// Help is the long-form description; defaults to ShortHelp until you have more to say.
func (p {{STRUCT}}) Help() string { return p.ShortHelp() }

func ({{STRUCT}}) Examples() []sw.Example {
	return []sw.Example{
		{Comment: "Run locally", Command: "sparkwing run {{NAME}}"},
	}
}

// Plan registers the pipeline's DAG on the passed-in *Plan. run
// carries run-time environment: run.Git (repo state), run.Trigger
// (what started the run, such as local or github_app), run.Pipeline
// (registered name). Typed inputs arrive as the third parameter.
func ({{STRUCT}}) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	sw.Job(plan, run.Pipeline, &{{STRUCT}}Job{})
	return nil
}

type {{STRUCT}}Job struct{ sw.Base }

func (j *{{STRUCT}}Job) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

// Paths in Exec / Bash / ReadFile are relative to the repo root, not
// .sparkwing/. See WorkDir().
func ({{STRUCT}}Job) run(ctx context.Context) error {
	sw.Info(ctx, "replace this stub with your logic")
	// Shell out and propagate failure:
	//   if _, err := sw.Bash(ctx, "go test ./...").Run(); err != nil {
	//           return err
	//   }
	return nil
}

func init() {
	sw.RegisterEntrypoint[sw.NoInputs]("{{STRUCT}}", func() sw.Pipeline[sw.NoInputs] { return &{{STRUCT}}{} })
}
`

const buildTestDeployTemplate = `package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// {{STRUCT}} is a build/test/deploy pipeline.
//
//	build -> test -> deploy
//
// See ` + "`sparkwing docs read --topic sdk`" + ` for SDK helpers.
type {{STRUCT}} struct{ sw.Base }

func (p {{STRUCT}}) ShortHelp() string { return {{SHORTLIT}} }

// Help is the long-form description; defaults to ShortHelp until you have more to say.
func (p {{STRUCT}}) Help() string { return p.ShortHelp() }

func ({{STRUCT}}) Examples() []sw.Example {
	return []sw.Example{
		{Comment: "Run locally", Command: "sparkwing run {{NAME}}"},
	}
}

// Plan registers the pipeline's DAG on the passed-in *Plan. run
// carries run-time environment: run.Git (repo state), run.Trigger
// (what started the run, such as local or github_app), run.Pipeline
// (registered name). Typed inputs arrive as the third parameter.
func ({{STRUCT}}) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	build := sw.Job(plan, "build", &{{STRUCT}}Build{})
	test := sw.Job(plan, "test", &{{STRUCT}}Test{}).Needs(build)
	sw.Job(plan, "deploy", &{{STRUCT}}Deploy{}).Needs(test)
	return nil
}

type {{STRUCT}}Build struct{ sw.Base }

func (j *{{STRUCT}}Build) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

// Paths in .Dir() / ReadFile are relative to the repo root, not
// .sparkwing/. See WorkDir().
func ({{STRUCT}}Build) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"build step - replace with real logic\"`" + `).Run()
	return err
}

type {{STRUCT}}Test struct{ sw.Base }

func (j *{{STRUCT}}Test) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}Test) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"test step - replace with real logic\"`" + `).Run()
	return err
}

type {{STRUCT}}Deploy struct{ sw.Base }

func (j *{{STRUCT}}Deploy) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}Deploy) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"deploy step - replace with real logic\"`" + `).Run()
	return err
}

func init() {
	sw.RegisterEntrypoint[sw.NoInputs]("{{STRUCT}}", func() sw.Pipeline[sw.NoInputs] { return &{{STRUCT}}{} })
}
`

const ciPRCheckTemplate = `package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// {{STRUCT}} is a pull-request gate pipeline.
//
//	lint, test (in parallel) -> gate
//
// gate passes only when both lint and test pass. See ` + "`sparkwing docs read --topic sdk`" + ` for SDK helpers.
type {{STRUCT}} struct{ sw.Base }

func (p {{STRUCT}}) ShortHelp() string { return {{SHORTLIT}} }

// Help is the long-form description; defaults to ShortHelp until you have more to say.
func (p {{STRUCT}}) Help() string { return p.ShortHelp() }

func ({{STRUCT}}) Examples() []sw.Example {
	return []sw.Example{
		{Comment: "Run the gate locally", Command: "sparkwing run {{NAME}}"},
		{Comment: "Render the DAG without running", Command: "sparkwing pipeline plan --pipeline {{NAME}}"},
	}
}

// Plan registers the pipeline's DAG on the passed-in *Plan. run
// carries run-time environment: run.Git (repo state), run.Trigger
// (what started the run, such as local or github_app), run.Pipeline
// (registered name). Typed inputs arrive as the third parameter.
//
// Prefers gives matching eligible runners a head start without
// relaxing placement requirements.
func ({{STRUCT}}) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	lint := sw.Job(plan, "lint", &{{STRUCT}}Lint{})
	test := sw.Job(plan, "test", &{{STRUCT}}Test{}).Prefers("ci-linux")
	sw.Job(plan, "gate", &{{STRUCT}}Gate{}).Needs(lint, test).Inline()
	return nil
}

type {{STRUCT}}Lint struct{ sw.Base }

func (j *{{STRUCT}}Lint) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

// Paths in .Dir() / ReadFile are relative to the repo root, not
// .sparkwing/. See WorkDir().
func ({{STRUCT}}Lint) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"lint step - replace with your linter\"`" + `).Run()
	return err
}

type {{STRUCT}}Test struct{ sw.Base }

func (j *{{STRUCT}}Test) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}Test) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"test step - replace with your test command\"`" + `).Run()
	return err
}

type {{STRUCT}}Gate struct{ sw.Base }

func (j *{{STRUCT}}Gate) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}Gate) run(ctx context.Context) error {
	sw.Info(ctx, "all checks passed")
	return nil
}

func init() {
	sw.RegisterEntrypoint[sw.NoInputs]("{{STRUCT}}", func() sw.Pipeline[sw.NoInputs] { return &{{STRUCT}}{} })
}
`

const releaseTemplate = `package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// {{STRUCT}} is a release pipeline.
//
//	version-bump -> changelog -> publish
//
// A linear release flow: compute the next version, regenerate the
// changelog, then tag and publish. See ` + "`sparkwing docs read --topic sdk`" + ` for SDK helpers.
type {{STRUCT}} struct{ sw.Base }

func (p {{STRUCT}}) ShortHelp() string { return {{SHORTLIT}} }

// Help is the long-form description; defaults to ShortHelp until you have more to say.
func (p {{STRUCT}}) Help() string { return p.ShortHelp() }

func ({{STRUCT}}) Examples() []sw.Example {
	return []sw.Example{
		{Comment: "Run the release flow", Command: "sparkwing run {{NAME}}"},
		{Comment: "Render the DAG without running", Command: "sparkwing pipeline plan --pipeline {{NAME}}"},
	}
}

// Plan registers the pipeline's DAG on the passed-in *Plan. run
// carries run-time environment: run.Git (repo state), run.Trigger
// (what started the run, such as local or github_app), run.Pipeline
// (registered name). Typed inputs arrive as the third parameter.
func ({{STRUCT}}) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	bump := sw.Job(plan, "version-bump", &{{STRUCT}}VersionBump{})
	changelog := sw.Job(plan, "changelog", &{{STRUCT}}Changelog{}).Needs(bump)
	sw.Job(plan, "publish", &{{STRUCT}}Publish{}).Needs(changelog).Prefers("release")
	return nil
}

type {{STRUCT}}VersionBump struct{ sw.Base }

func (j *{{STRUCT}}VersionBump) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

// Paths in .Dir() / ReadFile are relative to the repo root, not
// .sparkwing/. See WorkDir().
func ({{STRUCT}}VersionBump) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"version-bump step - compute the next version\"`" + `).Run()
	return err
}

type {{STRUCT}}Changelog struct{ sw.Base }

func (j *{{STRUCT}}Changelog) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}Changelog) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"changelog step - regenerate the changelog\"`" + `).Run()
	return err
}

type {{STRUCT}}Publish struct{ sw.Base }

func (j *{{STRUCT}}Publish) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}Publish) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"publish step - tag and publish the release\"`" + `).Run()
	return err
}

func init() {
	sw.RegisterEntrypoint[sw.NoInputs]("{{STRUCT}}", func() sw.Pipeline[sw.NoInputs] { return &{{STRUCT}}{} })
}
`

const scheduledReportTemplate = `package jobs

import (
	"context"

	sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

// {{STRUCT}} is a scheduled report pipeline.
//
//	collect -> { gather-metrics, gather-errors, gather-usage } -> publish-report
//
// A fan-out report: collect seeds three independent gatherers that run
// in parallel, and publish-report converges them into one summary.
// See ` + "`sparkwing docs read --topic sdk`" + ` for SDK helpers.
type {{STRUCT}} struct{ sw.Base }

func (p {{STRUCT}}) ShortHelp() string { return {{SHORTLIT}} }

// Help is the long-form description; defaults to ShortHelp until you have more to say.
func (p {{STRUCT}}) Help() string { return p.ShortHelp() }

func ({{STRUCT}}) Examples() []sw.Example {
	return []sw.Example{
		{Comment: "Run the report now", Command: "sparkwing run {{NAME}}"},
		{Comment: "Render the fan-out DAG", Command: "sparkwing pipeline plan --pipeline {{NAME}}"},
	}
}

// Plan registers the pipeline's DAG on the passed-in *Plan. run
// carries run-time environment: run.Git (repo state), run.Trigger
// (what started the run, such as local or github_app), run.Pipeline
// (registered name). Typed inputs arrive as the third parameter.
func ({{STRUCT}}) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
	collect := sw.Job(plan, "collect", &{{STRUCT}}Collect{})
	metrics := sw.Job(plan, "gather-metrics", &{{STRUCT}}GatherMetrics{}).Needs(collect).Prefers("report")
	errs := sw.Job(plan, "gather-errors", &{{STRUCT}}GatherErrors{}).Needs(collect)
	usage := sw.Job(plan, "gather-usage", &{{STRUCT}}GatherUsage{}).Needs(collect)
	sw.Job(plan, "publish-report", &{{STRUCT}}PublishReport{}).Needs(metrics, errs, usage).Inline()
	return nil
}

type {{STRUCT}}Collect struct{ sw.Base }

func (j *{{STRUCT}}Collect) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

// Paths in .Dir() / ReadFile are relative to the repo root, not
// .sparkwing/. See WorkDir().
func ({{STRUCT}}Collect) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"collect step - gather the reporting window\"`" + `).Run()
	return err
}

type {{STRUCT}}GatherMetrics struct{ sw.Base }

func (j *{{STRUCT}}GatherMetrics) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}GatherMetrics) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"gather-metrics step - summarize metrics\"`" + `).Run()
	return err
}

type {{STRUCT}}GatherErrors struct{ sw.Base }

func (j *{{STRUCT}}GatherErrors) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}GatherErrors) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"gather-errors step - summarize errors\"`" + `).Run()
	return err
}

type {{STRUCT}}GatherUsage struct{ sw.Base }

func (j *{{STRUCT}}GatherUsage) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}GatherUsage) run(ctx context.Context) error {
	_, err := sw.Bash(ctx, ` + "`echo \"gather-usage step - summarize usage\"`" + `).Run()
	return err
}

type {{STRUCT}}PublishReport struct{ sw.Base }

func (j *{{STRUCT}}PublishReport) Work(w *sw.Work) (*sw.WorkStep, error) {
	sw.Step(w, "run", j.run)
	return nil, nil
}

func ({{STRUCT}}PublishReport) run(ctx context.Context) error {
	sw.Info(ctx, "report published")
	return nil
}

func init() {
	sw.RegisterEntrypoint[sw.NoInputs]("{{STRUCT}}", func() sw.Pipeline[sw.NoInputs] { return &{{STRUCT}}{} })
}
`

func appendPipelineYAML(existing []byte, name string, hidden bool, trigger string) ([]byte, error) {
	if _, err := projectconfig.Parse(existing); err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(existing, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: top-level YAML is not a mapping", projectconfig.Filename)
	}
	root := doc.Content[0]
	var pipelines *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "pipelines" {
			pipelines = root.Content[i+1]
			break
		}
	}
	if pipelines == nil {
		pipelines = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "pipelines"}, pipelines)
	} else if pipelines.Tag == "!!null" {
		pipelines.Kind, pipelines.Tag, pipelines.Value = yaml.SequenceNode, "!!seq", ""
	}
	if pipelines.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s: pipelines must be a sequence", projectconfig.Filename)
	}
	var entry bytes.Buffer
	fmt.Fprintf(&entry, "  - name: %s\n    entrypoint: %s\n", name, kebabToPascal(name))
	if hidden {
		entry.WriteString("    hidden: true\n")
	}
	entry.WriteString(trigger)
	var added yaml.Node
	if err := yaml.Unmarshal(entry.Bytes(), &added); err != nil {
		return nil, err
	}
	pipelines.Content = append(pipelines.Content, added.Content[0].Content[0])
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	if _, err := projectconfig.Parse(b.Bytes()); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func triggerEvents(trigger string) []string {
	var out []string
	for _, event := range triggerEventNames {
		if event == manualTrigger {
			continue
		}
		if strings.Contains(trigger, "\n      "+event+":") {
			out = append(out, event)
		}
	}
	return out
}
