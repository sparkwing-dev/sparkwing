package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"github.com/sparkwing-dev/sparkwing/internal/bincache"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/ndjson"
	"github.com/sparkwing-dev/sparkwing/internal/pipelineentry"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type Pipeline struct {
	runspec.PipelinePresentation
	Triggers   []string `json:"triggers,omitempty"`
	Entrypoint string   `json:"entrypoint,omitempty"`
	// PinnedProfile is the profile: the pipeline's sparkwing.yaml entry names;
	// the pipeline runs only through `pipeline trigger <pipeline> --profile` with it.
	PinnedProfile string `json:"pinned_profile,omitempty"`
}

type PipelineIndex struct {
	Name       string   `json:"name"`
	Short      string   `json:"short,omitempty"`
	Entrypoint string   `json:"entrypoint,omitempty"`
	Triggers   []string `json:"triggers,omitempty"`
}

func (p Pipeline) index() PipelineIndex {
	short := p.Short
	if short == "" {
		short, _, _ = strings.Cut(p.Help, "\n")
	}
	return PipelineIndex{Name: p.Name, Short: short, Entrypoint: p.Entrypoint, Triggers: p.Triggers}
}

func runPipelineList(inv clisurface.Invocation) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, inv.Output(color.IsInteractiveStdout()))
	}
	format := inv.Output(color.IsInteractiveStdout())
	includeHidden, query := inv.Bool("all"), inv.Value("search")
	if inv.Has("search") {
		if strings.TrimSpace(query) == "" {
			return errors.New("pipeline list: --search needs at least one token")
		}
		return searchPipelines(query, format)
	}
	pipelines, err := gatherPipelinesCatalog(includeHidden)
	if err != nil {
		return err
	}
	switch format {
	case "json":

		index := make([]PipelineIndex, 0, len(pipelines))
		for _, a := range pipelines {
			index = append(index, a.index())
		}
		return ndjson.Write(os.Stdout, index)
	case "plain":
		for _, a := range pipelines {
			fmt.Println(opsview.DisplayText(a.Name))
		}
		return nil
	default:
		printPipelineTable(os.Stdout, pipelines, pipelinesBuilt)
		return nil
	}
}

func searchPipelines(query, format string) error {
	pipelines, err := gatherPipelinesCatalog(true)
	if err != nil {
		return err
	}
	tokens := strings.Fields(strings.ToLower(query))
	type scored struct {
		PipelineIndex
		Score int `json:"score"`
	}
	var results []scored
	for _, a := range pipelines {
		if s := scorePipeline(a, tokens); s > 0 {
			results = append(results, scored{PipelineIndex: a.index(), Score: s})
		}
	}
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return results[i].Name < results[j].Name
	})
	switch format {
	case "json":

		return ndjson.Write(os.Stdout, results)
	case "plain":
		for _, r := range results {
			fmt.Println(opsview.DisplayText(r.Name))
		}
		return nil
	}
	if len(results) == 0 {
		fmt.Printf("no pipelines matched %q (try `%s` to see everything)\n", query, followUpCommand("pipeline list"))
		return nil
	}
	const widthCap = 24
	nameWidth := 0
	for _, r := range results {
		if n := len(r.Name); n > nameWidth {
			nameWidth = n
		}
	}
	nameWidth = min(nameWidth, widthCap)
	fmt.Printf("query: %s (%d match%s)\n\n", opsview.DisplayText(query), len(results), plural(len(results)))
	for _, r := range results {
		fmt.Printf("  %-*s  %s\n", nameWidth, opsview.DisplayText(r.Name), opsview.DisplayText(r.Short))
	}
	return nil
}

func scorePipeline(a Pipeline, tokens []string) int {
	fields := []struct {
		weight int
		text   string
	}{
		{100, a.Name},
		{40, a.Short},
		{20, a.Help},
		{20, strings.Join(a.Triggers, " ")},
	}
	score := 0
	for _, tok := range tokens {
		best := 0
		for _, f := range fields {
			if strings.Contains(strings.ToLower(f.text), tok) && f.weight > best {
				best = f.weight
			}
		}
		if best == 0 {
			return 0
		}
		score += best
	}
	return score
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "es"
}

func runPipelineShow(inv clisurface.Invocation) error {
	return runPipelineShowCommand(inv, withPipelineEntry)
}

func runPipelineShowCommand(inv clisurface.Invocation, withEntry func(string, func(context.Context, pipelineInspection, string) error) error) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, inv.Output(color.IsInteractiveStdout()))
	}
	format := inv.Output(color.IsInteractiveStdout())
	pipelineName, secretsOnly, showWithheld := inv.Value("pipeline"), inv.Bool("secrets"), inv.Bool("show-withheld")
	if pipelineName == "" {
		PrintHelp(cmdPipelineShow, os.Stderr)
		return errors.New("pipeline show: --pipeline is required")
	}
	name := pipelineName
	found := Pipeline{PipelinePresentation: runspec.PipelinePresentation{Name: name}}
	var schema runspec.PipelinePresentation
	err := withEntry(name, func(ctx context.Context, entry pipelineInspection, dir string) error {
		cfg, err := projectconfig.Load(filepath.Join(dir, ".sparkwing", projectconfig.Filename))
		if err != nil {
			return err
		}
		identity, err := clisurface.ResolvePipeline(cfg, name)
		if err != nil {
			return err
		}
		found.Entrypoint = identity.Entrypoint
		for _, pipeline := range cfg.Registry().Pipelines {
			if pipeline.Name == name {
				found.PinnedProfile, found.Triggers = pipeline.Profile, summarizeTriggerList(pipeline.On)
				break
			}
		}
		entry.planner.ShowWithheld = showWithheld
		schema, err = entry.presentation(ctx)
		return err
	})
	if err != nil {
		return err
	}
	if secretsOnly {
		return describePipelineSecrets(name, format, schema.Secrets)
	}
	found.PipelinePresentation = schema
	switch format {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		return enc.Encode(found)
	case "plain":
		fmt.Println(found.Name)
		return nil
	default:
		printPipelineDetail(&found)
		return nil
	}
}

func describePipelineSecrets(name, format string, secrets []nodewire.SecretDeclaration) error {
	if secrets == nil {
		secrets = []nodewire.SecretDeclaration{}
	}
	if format == "json" {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"pipeline": name, "secrets": secrets})
	}
	fmt.Println(opsview.DisplayText(name) + " secrets")
	fmt.Println()
	if len(secrets) == 0 {
		fmt.Println("  (none declared)")
		return nil
	}
	width := 4
	for _, s := range secrets {
		width = max(width, len(s.Name))
	}
	for _, s := range secrets {
		req := "optional"
		if !s.Optional {
			req = "required"
		}
		fmt.Printf("  %-*s  %s\n", width, opsview.DisplayText(s.Name), req)
	}
	return nil
}

func gatherPipelinesCatalog(includeHidden bool) ([]Pipeline, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	_, cfg, err := projectconfig.Discover(cwd)
	if err != nil {
		return nil, err
	}
	describeByName := map[string]runspec.PipelinePresentation{}
	if sparkwingDir, ok := walkUpForSparkwing(cwd); ok {
		if schema, serr := readDescribeCache(context.Background(), sparkwingDir); serr == nil {
			for _, dp := range schema {
				describeByName[dp.Name] = dp
			}
		}
	}
	var out []Pipeline
	if cfg != nil {
		for _, p := range cfg.Registry().Pipelines {
			if p.Hidden && !includeHidden {
				continue
			}
			a := Pipeline{
				PipelinePresentation: runspec.PipelinePresentation{Name: p.Name},
				Entrypoint:           p.Entrypoint,
				PinnedProfile:        p.Profile,
				Triggers:             summarizeTriggerList(p.On),
			}
			if dp, ok := describeByName[p.Entrypoint]; ok {
				dp.Name = a.Name
				a.PipelinePresentation = dp
			}
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func summarizeTriggerList(t pipelines.Triggers) []string {
	var out []string
	if t.Push != nil {
		if len(t.Push.Branches) > 0 {
			out = append(out, "push:"+strings.Join(t.Push.Branches, ","))
		} else {
			out = append(out, "push")
		}
	}
	if t.PullRequest != nil {
		if len(t.PullRequest.Branches) > 0 {
			out = append(out, "pull_request:"+strings.Join(t.PullRequest.Branches, ","))
		} else {
			out = append(out, "pull_request")
		}
	}
	if t.Webhook != nil {
		out = append(out, "webhook:"+t.Webhook.Path)
	}
	switch len(t.Schedule) {
	case 0:
	case 1:
		out = append(out, "schedule:"+t.Schedule[0].Cron)
	default:
		out = append(out, fmt.Sprintf("schedule:%d entries", len(t.Schedule)))
	}
	if t.PreHook != nil {
		out = append(out, "pre-commit")
	}
	if t.PostHook != nil {
		out = append(out, "pre-push")
	}
	if t.PostCommitHook != nil {
		out = append(out, "post-commit")
	}
	return out
}

// perf: built is asked only when no pipeline has a description; a listing never compiles.
func printPipelineTable(w io.Writer, pipelineList []Pipeline, built func() bool) {
	if len(pipelineList) == 0 {
		fmt.Fprintln(w, "(no pipelines)")
		return
	}
	const widthCap = 30
	nameWidth := 0
	for _, a := range pipelineList {
		if n := len(a.Name); n > nameWidth {
			nameWidth = n
		}
	}
	nameWidth = min(nameWidth, widthCap)
	for _, a := range pipelineList {
		short := a.Short
		if short == "" {
			short = a.Help
		}
		fmt.Fprintf(w, "  %-*s  %s\n", nameWidth, opsview.DisplayText(a.Name), opsview.DisplayText(short))
	}
	if !slices.ContainsFunc(pipelineList, func(a Pipeline) bool { return a.Short != "" || a.Help != "" }) && !built() {
		fmt.Fprintln(w, "\nDescriptions appear once the pipelines are built; run `"+followUpCommand("cache warm")+"` to build them now.")
	}
}

func pipelinesBuilt() bool {
	cwd, err := os.Getwd()
	if err != nil {
		return true
	}
	dir, ok := walkUpForSparkwing(cwd)
	if !ok {
		return true
	}
	if ts, err := pipelineentry.IsTypeScript(dir); err != nil || ts {
		return true
	}
	key, _, err := pipelineBinaryKey(context.Background(), dir)
	if err != nil {
		return true
	}
	cached, err := bincache.PipelineEntry(key)
	if err != nil {
		return true
	}
	lease, found, err := cached.Acquire(context.Background())
	return err != nil || found && lease.Release() == nil
}

func printPipelineDetail(a *Pipeline) {
	fmt.Printf("name:  %s\n", opsview.DisplayText(a.Name))
	if a.Entrypoint != "" {
		fmt.Printf("entrypoint: %s\n", opsview.DisplayText(a.Entrypoint))
	}
	if a.PinnedProfile != "" {
		fmt.Printf("pinned: profile %s (run with: %s)\n", opsview.DisplayText(a.PinnedProfile), followUpCommand("pipeline trigger %s --profile %s", opsview.DisplayText(a.Name), opsview.DisplayText(a.PinnedProfile)))
	}
	if len(a.Risks) > 0 {
		fmt.Printf("risks: %s\n", opsview.DisplayText(strings.Join(a.Risks, ", ")))
	}
	if len(a.Triggers) > 0 {
		fmt.Printf("triggers: %s\n", opsview.DisplayText(strings.Join(a.Triggers, ", ")))
	}
	if a.Short != "" {
		fmt.Printf("\nshort: %s\n", opsview.DisplayText(a.Short))
	}
	if a.Help != "" && a.Help != a.Short {
		fmt.Printf("\n%s\n", opsview.DisplayText(a.Help))
	}
	if len(a.Args) > 0 {
		fmt.Println("\nargs:")
		for _, x := range a.Args {
			tag := "[optional]"
			if x.Required {
				tag = "[required]"
			}
			dflt := ""
			if x.Default != nil {
				dflt = " (default: " + *x.Default + ")"
			}
			fmt.Printf("  --%-20s %s %s  %s%s\n",
				opsview.DisplayText(x.Name+" <"+x.Type+">"), tag, opsview.DisplayText(x.Type), opsview.DisplayText(x.Description), opsview.DisplayText(dflt))
		}
	}
	if len(a.EnvVars) > 0 {
		fmt.Println("\nenvironment variables:")
		for _, e := range a.EnvVars {
			line := "  " + e.Name
			if e.Description != "" {
				line += "  " + e.Description
			}
			if e.Default != nil {
				line += "  (default: " + *e.Default + ")"
			}
			fmt.Println(opsview.DisplayText(line))
		}
	}
	if len(a.Examples) > 0 {
		fmt.Println("\nexamples:")
		for i, e := range a.Examples {
			if i > 0 {
				fmt.Println()
			}
			if e.Comment != "" {
				fmt.Printf("  # %s\n", opsview.DisplayText(e.Comment))
			}
			fmt.Printf("  %s\n", opsview.DisplayText(e.Command))
		}
	}
}
