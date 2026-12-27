package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/opsview"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
	"github.com/sparkwing-dev/sparkwing/internal/ndjson"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"

	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/gotoolchain"
	"github.com/sparkwing-dev/sparkwing/internal/repos"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
	"github.com/sparkwing-dev/sparkwing/pkg/docs"
)

func fleetGit(dir string, args ...string) (string, error) {
	return runGit(dir, args...)
}

func guideVersions() []string {
	entries := docs.MigrationsList()
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Version)
	}
	return out
}

func guidesFor(from, to string) []repos.Guide {
	entries, err := docs.MigrationsBetween(from, to)
	if err != nil {
		return nil
	}
	out := make([]repos.Guide, 0, len(entries))
	for _, e := range entries {
		out = append(out, repos.Guide{Version: e.Version, Title: e.Title, Summary: e.Summary})
	}
	return out
}

func buildFleet(latest string, connect controllerConnector) ([]repos.Repo, error) {
	cands, err := repos.CandidatePaths()
	if err != nil {
		return nil, err
	}
	obs, err := observeRuns(connect)
	var stopped noLocalControllerError
	if errors.As(err, &stopped) {
		// safety: the fleet itself is local; only last-run columns need the controller, so a stopped one leaves them empty.
		fmt.Fprintf(os.Stderr, "sparkwing: %s; last runs are not shown\n", stopped.refusal.Message)
		obs, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	gv := guideVersions()
	fleet := repos.DeriveFleet(cands, obs, fleetGit, latest, func(pin, lt string) int {
		return repos.GuidesBehind(gv, pin, lt)
	})
	return fleet, nil
}

func observeRuns(connect controllerConnector) ([]repos.RunObservation, error) {
	ctx := context.Background()
	reader, closeTransport, err := resolveRunReader(ctx, "", connect)
	if err != nil {
		return nil, err
	}
	defer closeTransport()
	return repoRunObservations(ctx, reader)
}

func repoRunObservations(ctx context.Context, reader controllerwire.RunReader) ([]repos.RunObservation, error) {
	page, err := reader.ListRuns(ctx, controllerwire.RunQuery{Limit: 500})
	if err != nil {
		return nil, err
	}
	out := make([]repos.RunObservation, 0, len(page.Runs))
	for _, run := range page.Runs {
		if run.Inputs.Git.Repository.Display == "" {
			continue
		}
		at := time.Time{}
		if run.StartedAt != nil {
			at = *run.StartedAt
		}
		out = append(out, repos.RunObservation{Repo: run.Inputs.Git.Repository.Display, Pipeline: run.Inputs.Pipeline, At: at})
	}
	return out, nil
}

func runReposList(inv clisurface.Invocation) error {
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, inv.Output(color.IsInteractiveStdout()))
	}
	output := inv.Output(color.IsInteractiveStdout())
	checkouts := inv.Bool("checkouts")
	pipelines := !inv.Has("pipelines") || inv.Bool("pipelines")
	if checkouts {
		return listCheckouts(output, pipelines)
	}
	if inv.Has("pipelines") {
		return errors.New("repos list: --pipelines applies to --checkouts")
	}

	latest, _ := fetchLatestSDK()
	fleet, err := buildFleet(latest, connectorFor(inv.Command.Path))
	if err != nil {
		return err
	}

	switch strings.ToLower(output) {
	case "json":

		return ndjson.Write(os.Stdout, fleetJSON(fleet, latest))
	case "plain":
		for _, r := range fleet {
			fmt.Printf("%s\t%s\t%s\t%s\n", opsview.DisplayText(r.Name), opsview.DisplayText(orDashStr(r.Pin)), opsview.DisplayText(orDashStr(r.Primary)), opsview.DisplayText(orDashStr(string(r.SDK))))
		}
		return nil
	}
	printFleet(fleet, latest)
	return nil
}

type fleetRepoJSON struct {
	Name         string              `json:"name"`
	Primary      string              `json:"primary,omitempty"`
	SDK          engineid.SDKKind    `json:"sdk,omitempty"`
	Pin          string              `json:"pin,omitempty"`
	Replace      string              `json:"replace,omitempty"`
	Latest       string              `json:"latest,omitempty"`
	GuidesBehind int                 `json:"guides_behind"`
	LastRun      string              `json:"last_run,omitempty"`
	LastPipeline string              `json:"last_pipeline,omitempty"`
	Status       string              `json:"status"`
	Worktrees    []fleetWorktreeJSON `json:"worktrees,omitempty"`
}

type fleetWorktreeJSON struct {
	Path string           `json:"path"`
	SDK  engineid.SDKKind `json:"sdk,omitempty"`
	Pin  string           `json:"pin,omitempty"`
}

func fleetJSON(fleet []repos.Repo, latest string) []fleetRepoJSON {
	out := make([]fleetRepoJSON, 0, len(fleet))
	for _, r := range fleet {
		row := fleetRepoJSON{
			Name:         r.Name,
			Primary:      r.Primary,
			SDK:          r.SDK,
			Pin:          r.Pin,
			Replace:      r.Replace,
			Latest:       latest,
			GuidesBehind: r.GuidesBehind,
			LastPipeline: r.LastPipeline,
			Status:       r.Status,
		}
		if !r.LastRun.IsZero() {
			row.LastRun = r.LastRun.Format(time.RFC3339)
		}
		for _, w := range r.DivergentWorktrees() {
			row.Worktrees = append(row.Worktrees, fleetWorktreeJSON{Path: w.Path, SDK: w.SDK, Pin: w.Pin})
		}
		out = append(out, row)
	}
	return out
}

func printFleet(fleet []repos.Repo, latest string) {
	if len(fleet) == 0 {
		fmt.Println(color.Dim("no sparkwing repos found (run a pipeline or add one with `" + followUpCommand("repos add") + "`)"))
		return
	}
	fmt.Printf("Fleet: %d repo(s)", len(fleet))
	if latest != "" {
		fmt.Printf("   latest SDK: %s", latest)
	}
	fmt.Println()
	for _, r := range fleet {
		pin := orDashStr(r.Pin)
		if r.Replace != "" {
			pin = "replaced"
		}
		behind := ""
		if r.GuidesBehind > 0 {
			behind = color.Yellow(fmt.Sprintf(" (%d guide(s) behind)", r.GuidesBehind))
		}
		last := "never"
		if !r.LastRun.IsZero() {
			last = r.LastRun.Format("2006-01-02")
			if r.LastPipeline != "" {
				last += " " + r.LastPipeline
			}
		}
		fmt.Printf("  %-24s %-10s %-14s%s  last-run: %s\n", opsview.DisplayText(r.Name), opsview.DisplayText(orDashStr(string(r.SDK))), opsview.DisplayText(pin), behind, opsview.DisplayText(last))
		if r.Status == "runs-only" {
			fmt.Printf("      %s\n", color.Dim("observed in runs; no local checkout registered"))
		} else if r.Primary != "" {
			fmt.Printf("      %s\n", color.Dim(opsview.DisplayText(r.Primary)))
		}
		for _, w := range r.DivergentWorktrees() {
			fmt.Printf("      %s\n", color.Dim(fmt.Sprintf("worktree pins %s: %s", opsview.DisplayText(orDashStr(w.Pin)), opsview.DisplayText(w.Path))))
		}
	}
}

func runReposUpdate(inv clisurface.Invocation) error {
	return runReposUpdateWith(inv, func(latest string) ([]repos.Repo, error) { return buildFleet(latest, controllerOptions) }, func(fleet []repos.Repo, config repos.UpdateConfig) []repos.Verdict {
		return repos.UpdateFleet(&execOps{ctx: config.Context}, fleet, config)
	})
}

func runReposUpdateWith(inv clisurface.Invocation, readFleet func(string) ([]repos.Repo, error), update func([]repos.Repo, repos.UpdateConfig) []repos.Verdict) error {
	output := inv.Output(color.IsInteractiveStdout())
	if inv.Help() {
		return writeCommandHelp(surfaceHelp(inv.Command), os.Stdout, output)
	}
	if inv.Bool("in-place") {
		return updatePinInPlace(inv)
	}
	if inv.Bool("all-repos") && !inv.Bool("dry-run") && !inv.Bool("yes") {
		return &clisurface.UsageError{Path: inv.Command.Path, Message: "--all-repos requires --yes to apply changes; use --dry-run to preview"}
	}
	target := strings.TrimSpace(inv.Value("version"))
	lookupCtx, cancel := context.WithTimeout(context.Background(), versionFetchTimeout)
	defer cancel()
	target, err := updateSDKVersion(lookupCtx, target)
	if err != nil {
		return fmt.Errorf("repos update: resolve permitted Go SDK: %w", err)
	}

	fleet, err := readFleet(target)
	if err != nil {
		return err
	}
	if !inv.Bool("all-repos") {
		selected, err := selectRepo(fleet, "")
		if err != nil {
			return err
		}
		fleet = []repos.Repo{selected}
	}

	// The first Ctrl-C ends the walk and lets the repo in flight restore
	// its module files; the second one, with the handler gone, kills.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx = gotoolchain.WithSession(ctx, nil, nil)
	defer stop()
	go func() {
		<-ctx.Done()
		stop()
	}()

	cfg := repos.UpdateConfig{
		Target:    target,
		Apply:     !inv.Bool("dry-run"),
		Verify:    inv.Bool("verify"),
		GuidesFor: guidesFor,
		Progress: func(repo, msg string) {
			fmt.Fprintf(os.Stderr, "%s: %s\n", opsview.DisplayText(repo), opsview.DisplayText(msg))
		},
		Context: ctx,
	}
	verdicts := update(fleet, cfg)

	if strings.ToLower(output) == "json" {
		if err := ndjson.Write(os.Stdout, verdicts); err != nil {
			return err
		}
	} else if output == "plain" {
		for _, verdict := range verdicts {
			if _, err := fmt.Fprintln(os.Stdout, verdict.Repo); err != nil {
				return err
			}
		}
	} else {
		printVerdicts(verdicts, fleet, cfg)
	}
	if ctx.Err() != nil {
		return exitErrorf(130, "interrupted after %d of %d repo(s); the repo in flight had its module files restored", len(verdicts), len(fleet))
	}
	if brokenCount(verdicts) > 0 {
		return exitErrorf(1, "%d repo(s) broke on the bump", brokenCount(verdicts))
	}
	return nil
}

func scopeFleet(fleet []repos.Repo, match string) []repos.Repo {
	abs, _ := filepath.Abs(match)
	var out []repos.Repo
	for _, r := range fleet {
		if strings.EqualFold(r.Name, match) || r.Primary == match || (abs != "" && r.Primary == abs) {
			out = append(out, r)
		}
	}
	return out
}

func brokenCount(vs []repos.Verdict) int {
	n := 0
	for _, v := range vs {
		if v.Kind == repos.VerdictBroken {
			n++
		}
	}
	return n
}

func printVerdicts(vs []repos.Verdict, fleet []repos.Repo, cfg repos.UpdateConfig) {
	mode := "dry run"
	if cfg.Apply {
		mode = "apply"
	}
	fmt.Printf("Bumping %d repo(s) to %s (%s)\n", len(vs), opsview.DisplayText(cfg.Target), mode)
	for _, v := range vs {
		printOneVerdict(v)
	}
	fmt.Println()
	fmt.Printf("Summary: %s\n", repos.SummarizeVerdicts(vs))
	if !cfg.Apply && anyActionable(vs) {
		fmt.Println(color.Dim("re-run without --dry-run to write and commit the bumps"))
	}
}

func anyActionable(vs []repos.Verdict) bool {
	for _, v := range vs {
		if v.Kind == repos.VerdictClean || v.Kind == repos.VerdictPlanDiffers {
			return true
		}
	}
	return false
}

func printOneVerdict(v repos.Verdict) {
	var label string
	switch v.Kind {
	case repos.VerdictClean:
		label = color.Green("clean")
	case repos.VerdictPlanDiffers:
		label = color.Yellow("plan-differs")
	case repos.VerdictBroken:
		label = color.Red("broken")
	case repos.VerdictUpToDate:
		label = color.Dim("up-to-date")
	case repos.VerdictInterrupted:
		label = color.Yellow("interrupted")
	default:
		label = color.Dim(string(v.Kind))
	}
	pins := ""
	if v.FromPin != "" {
		pins = fmt.Sprintf(" %s -> %s", v.FromPin, orDashStr(v.ToPin))
	}
	committed := ""
	if v.Committed {
		committed = color.Dim(" [committed]")
	}
	fmt.Printf("  %-24s %s%s%s\n", opsview.DisplayText(v.Repo), label, opsview.DisplayText(pins), committed)
	if v.Detail != "" {
		fmt.Printf("      %s\n", color.Dim(opsview.DisplayText(v.Detail)))
	}
	if v.Err != "" {
		fmt.Printf("      %s\n", color.Red(opsview.DisplayText(v.Err)))
	}
	for _, pd := range v.Diffs {
		for _, line := range repos.RenderDiff(pd) {
			fmt.Printf("    %s\n", opsview.DisplayText(line))
		}
	}

	if len(v.Guides) > 0 {
		fmt.Printf("      %s\n", color.Dim("migration guides in range:"))
		for _, g := range v.Guides {
			title := g.Title
			if title == "" {
				title = g.Summary
			}
			fmt.Printf("        %s  %s\n", opsview.DisplayText(g.Version), color.Dim(opsview.DisplayText(title)))
		}
	}
}

type execOps struct {
	ctx context.Context
}

func (o execOps) context() context.Context {
	if o.ctx == nil {
		return context.Background()
	}
	return o.ctx
}

func (execOps) Dirty(dir string) (bool, error) {
	out, err := runGit(dir, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

func (execOps) Pin(sparkwingDir string) (pin, replace string) {
	return repos.SDKPin(sparkwingDir)
}

func (execOps) Pipelines(sparkwingDir string) ([]string, error) {
	return repos.PipelineNamesForRepo(filepath.Dir(sparkwingDir))
}

func (o execOps) Plan(sparkwingDir, pipeline string) (repos.Plan, error) {
	self, err := os.Executable()
	if err != nil {
		self = "sparkwing"
	}
	cmd := procenv.ControlCommandContext(o.context(), os.Environ(), self, "pipeline", "plan", "--pipeline", pipeline, "-o", "json")
	cmd.Dir = filepath.Dir(sparkwingDir)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return repos.Plan{}, fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return parsePlanDoc(pipeline, stdout.Bytes())
}

func (execOps) Snapshot(sparkwingDir string) ([]byte, error) {
	snap, err := readModSnapshot(sparkwingDir)
	if err != nil {
		return nil, err
	}
	return json.Marshal(snap)
}

func readModSnapshot(sparkwingDir string) (modSnapshot, error) {
	goMod, err := os.ReadFile(filepath.Join(sparkwingDir, "go.mod"))
	if err != nil {
		return modSnapshot{}, fmt.Errorf("read go.mod: %w", err)
	}
	goSum, err := os.ReadFile(filepath.Join(sparkwingDir, "go.sum"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return modSnapshot{}, fmt.Errorf("read go.sum: %w", err)
	}
	return modSnapshot{GoMod: goMod, GoSum: goSum, HadSum: err == nil}, nil
}

var errModulesEdited = errors.New("go.mod or go.sum was edited after the bump, so neither was restored; review `git diff` and undo the bump by hand")

func (o execOps) Restore(sparkwingDir string, raw, left []byte) error {
	var snap modSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return err
	}
	// safety: an interrupted update restores too, so its ended context must not stop the wait for the lock.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(o.context()), userconfig.ProjectHoldLimit)
	defer cancel()
	project, err := userconfig.LockProject(ctx, sparkwingDir)
	if err != nil {
		return err
	}
	defer project.Unlock()
	current, err := readModSnapshot(sparkwingDir)
	if err != nil {
		return err
	}
	if left != nil {
		var bumped modSnapshot
		if err := json.Unmarshal(left, &bumped); err != nil {
			return err
		}
		if !current.equal(bumped) {
			return errModulesEdited
		}
	}
	if err := replaceModuleFile(project, "go.mod", current.GoMod, snap.GoMod); err != nil {
		return err
	}
	sumPath := filepath.Join(sparkwingDir, "go.sum")
	switch {
	case snap.HadSum && current.HadSum:
		return replaceModuleFile(project, "go.sum", current.GoSum, snap.GoSum)
	case snap.HadSum:
		return fssecure.ReplaceFile(sumPath, snap.GoSum, 0o644)
	case current.HadSum:
		return os.Remove(sumPath)
	}
	return nil
}

func replaceModuleFile(project *userconfig.LockedProject, name string, from, to []byte) error {
	// safety: go does not take the project lock, so its edits are caught under the file's own.
	return userconfig.EditUnderFileLock(filepath.Join(project.Dir(), name), func(found []byte) ([]byte, error) {
		if !bytes.Equal(found, from) {
			return nil, errModulesEdited
		}
		return to, nil
	})
}

func (o execOps) Bump(sparkwingDir, version string) (left []byte, err error) {
	target := engine.GoModule + "@" + version
	// safety: locked, so no other command's edit is taken for part of the bump and restored away.
	project, err := userconfig.LockProject(o.context(), sparkwingDir)
	if err != nil {
		return nil, err
	}
	defer project.Unlock()
	ctx, cancel := context.WithTimeout(gotoolchain.WithSession(o.context(), nil, nil), userconfig.ProjectHoldLimit)
	defer cancel()
	defer func() {
		after, snapErr := o.Snapshot(sparkwingDir)
		left, err = after, errors.Join(err, snapErr)
	}()
	if out, err := runGoModCmd(ctx, sparkwingDir, "get", target); err != nil {
		return nil, fmt.Errorf("go get %s: %w: %s", target, err, out)
	}
	if out, err := runGoModCmd(ctx, sparkwingDir, "mod", "tidy"); err != nil {
		return nil, fmt.Errorf("go mod tidy: %w: %s", err, out)
	}
	return nil, nil
}

func (o execOps) Verify(dir string) error {
	if _, err := os.Stat(filepath.Join(dir, ".pre-commit-config.yaml")); err != nil {
		return fmt.Errorf("no cheap gate found (add a .pre-commit-config.yaml or drop --verify)")
	}
	if _, err := exec.LookPath("pre-commit"); err != nil {
		return fmt.Errorf("pre-commit not on PATH; install it or drop --verify")
	}
	cmd := procenv.HostCommandContext(o.context(), "pre-commit", "run", "--all-files")
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pre-commit failed: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

func (execOps) Commit(dir, message string) error {
	if _, err := runGit(dir, "add", ".sparkwing/go.mod", ".sparkwing/go.sum"); err != nil {
		return err
	}
	if _, err := runGit(dir, "commit", "-m", message); err != nil {
		// A refused commit (a pre-commit hook, usually) leaves the bump
		// staged; the restore that follows only rewrites the worktree.
		if _, rerr := runGit(dir, "reset", "-q", "--", ".sparkwing/go.mod", ".sparkwing/go.sum"); rerr != nil {
			return fmt.Errorf("%w (and unstaging failed: %v)", err, rerr)
		}
		return err
	}
	return nil
}

type modSnapshot struct {
	GoMod  []byte `json:"go_mod"`
	GoSum  []byte `json:"go_sum"`
	HadSum bool   `json:"had_sum"`
}

func (s modSnapshot) equal(other modSnapshot) bool {
	return bytes.Equal(s.GoMod, other.GoMod) && bytes.Equal(s.GoSum, other.GoSum) && s.HadSum == other.HadSum
}

func runGoModCmd(ctx context.Context, dir string, args ...string) (string, error) {
	ctx = gotoolchain.WithSession(ctx, nil, nil)
	env, err := gotoolchain.BuildEnv(ctx, dir, nil, "")
	if err != nil {
		return "", err
	}
	cmd := procenv.ControlCommandContext(ctx, env, "go", args...)
	cmd.Dir = dir

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err = cmd.Run()
	if err != nil {
		if explanation := gotoolchain.ExplainOutput(ctx, out.String(), env); explanation != nil {
			return "", explanation
		}
	}
	return strings.TrimSpace(out.String()), err
}

func parsePlanDoc(pipeline string, raw []byte) (repos.Plan, error) {
	var doc planPreviewDoc
	if err := json.Unmarshal(bytes.TrimSpace(raw), &doc); err != nil {
		return repos.Plan{}, fmt.Errorf("parse plan JSON: %w", err)
	}
	name := doc.Pipeline
	if name == "" {
		name = pipeline
	}
	plan := repos.Plan{Pipeline: name}
	for _, n := range doc.Jobs {
		pn := repos.PlanNode{
			ID:          n.ID,
			Deps:        n.Deps,
			Decision:    n.Decision,
			IsApproval:  n.IsApproval,
			OnFailureOf: n.OnFailureOf,
		}
		if n.Work != nil {
			for _, s := range n.Work.Steps {
				pn.Steps = append(pn.Steps, repos.PlanStep{ID: s.ID, Needs: s.Needs, Decision: s.Decision})
			}
		}
		plan.Nodes = append(plan.Nodes, pn)
	}
	return plan, nil
}

func updatePinInPlace(inv clisurface.Invocation) error {
	for _, name := range []string{"verify", "all-repos"} {
		if inv.Has(name) {
			return &clisurface.UsageError{Path: inv.Command.Path, Message: "--" + name + " works on tracked repositories; drop it or drop --in-place"}
		}
	}
	version := inv.Value("version")
	if inv.Has("version") && !validUpdateVersion(version) {
		return &clisurface.UsageError{Path: inv.Command.Path, Message: "--version must be a canonical release tag such as v0.48.1; omit it for latest"}
	}
	mode := inv.Output(color.IsInteractiveStdout())
	if inv.Bool("dry-run") {
		return runUpdateCheck("sdk", version, false, false, mode)
	}
	result, err := updateSDK(version)
	if err != nil {
		return err
	}
	return writeUpdateReceipt(os.Stdout, result, mode)
}
