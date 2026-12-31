package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

func TestLocalRunSelectionsReachPreparationSealingAndReplan(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles real SDK revisions")
	}
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("SPARKWING_CONFIG", filepath.Join(home, "missing.yaml"))
	repo := initSnapshotRepo(t)
	dir := filepath.Join(repo, ".sparkwing")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := `package main
import("context";"os";"fmt";sw "github.com/sparkwing-dev/sparkwing/sparkwing")
type pipeline struct{sw.Base}
func(pipeline) Help()string{data,err:=os.ReadFile("revision.txt");if err!=nil{return err.Error()};return "REVISION"+"/"+string(data)}
func(pipeline) Plan(_ context.Context,p *sw.Plan,_ sw.NoInputs,r sw.RunContext)error{
 id:="discovery"
 if r.Pipeline!="" { data,err:=os.ReadFile("revision.txt");if err!=nil{return err};id=fmt.Sprintf("%s-%s-%s",r.Pipeline,"REVISION",data) }
 sw.Job(p,id,func(context.Context)error{return nil});return nil
}
func main(){sw.Register("OLDEntry",func()sw.Pipeline[sw.NoInputs]{return pipeline{}});sw.Register("HEADEntry",func()sw.Pipeline[sw.NoInputs]{return pipeline{}});sw.Main()}
`
	for _, rev := range []string{"OLD", "HEAD"} {
		writeSDKFixture(t, dir, strings.NewReplacer("REVISION", rev, "ENTRY", rev+"Entry").Replace(fixture))
		writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "pipelines:\n  - name: deploy-prod\n    entrypoint: "+rev+"Entry\n", 0o600)
		writeSnapshotFile(t, repo, "revision.txt", rev, 0o600)
		runSnapshotGit(t, repo, "add", ".")
		runSnapshotGit(t, repo, "commit", "-qm", rev)
		if rev == "OLD" {
			runSnapshotGit(t, repo, "tag", "OLD")
		}
	}
	old := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "OLD"))
	head := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "HEAD"))
	runSnapshotGit(t, repo, "remote", "add", "origin", "https://git.example/acme/source.git")
	runSnapshotGit(t, repo, "update-ref", "refs/remotes/origin/main", head)
	runSnapshotGit(t, repo, "branch", "feature", head)
	writeSnapshotFile(t, repo, "revision.txt", "DIRTY", 0o600)
	t.Chdir(repo)
	snapshots, err := nodehost.NewFileEnvironmentSnapshots(filepath.Join(home, "environments"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ ref, commit, code, entry, execution, sha, pipelineSHA string }{
		{ref: "OLD", entry: "OLDEntry", execution: "OLD", sha: old, pipelineSHA: old},
		{code: "OLD", entry: "HEADEntry", execution: "DIRTY", sha: head, pipelineSHA: old},
		{ref: "HEAD", entry: "HEADEntry", execution: "HEAD", sha: head, pipelineSHA: head},
		{ref: "feature", commit: old, entry: "OLDEntry", execution: "OLD", sha: old, pipelineSHA: old},
	} {
		t.Run(tc.ref+"/"+tc.code, func(t *testing.T) {
			args := []string{"run", "deploy-prod"}
			if tc.ref != "" {
				args = append(args, "--ref", tc.ref)
			}
			if tc.commit != "" {
				args = append(args, "--commit", tc.commit)
			}
			if tc.code != "" {
				args = append(args, "--pipeline-ref", tc.code)
			}
			inv, err := clisurface.Parse("sparkwing", args)
			if err != nil {
				t.Fatal(err)
			}
			flags, pass := runFlagsFromInvocation(inv)
			boundary := errors.New("selected engine boundary")
			wantRevision := "OLD"
			if tc.pipelineSHA == head {
				wantRevision = "HEAD"
			}
			err = dispatchRunWithEngine(inv, func(directory string, beforeExec func() error) error {
				raw, readErr := os.ReadFile(filepath.Join(directory, "main.go"))
				if readErr != nil || !strings.Contains(string(raw), `return "`+wantRevision+`"`) {
					t.Fatalf("engine selected from wrong source: %v", readErr)
				}
				if beforeExec == nil {
					t.Fatal("selected source has no engine replay cleanup")
				}
				return boundary
			})
			if !errors.Is(err, boundary) {
				t.Fatalf("selected source did not reach engine selection: %v", err)
			}
			var helpErr error
			help := captureStdout(t, func() { helpErr = runSparkwing(append(append([]string{}, args...), "--help", "-o=plain")) })
			wantHelp := "OLD"
			if tc.pipelineSHA == head {
				wantHelp = "HEAD"
			}
			if helpErr != nil || !strings.Contains(help, wantHelp) {
				t.Fatalf("help selected wrong source: %v: %s", helpErr, help)
			}
			prepared, err := prepareNativeLocalRun(t.Context(), home, dir, "deploy-prod", os.Environ(), snapshots, flags)
			if err != nil {
				t.Fatal(err)
			}
			request, err := prepareLocalRunRequest(t.Context(), prepared, flags, pass)
			if err != nil {
				t.Fatal(err)
			}
			request.Request.Team = "default"
			sealed, err := runspec.SealRequest(request.Request, runspec.IntakeFacts{RunID: "selected"})
			if err != nil {
				t.Fatal(err)
			}
			if sealed.Request.Git.SHA != tc.sha || sealed.Request.Source.Ref != tc.pipelineSHA || sealed.Request.Source.Entrypoint != tc.entry {
				t.Fatalf("wrong sealed selection: git=%+v source=%+v", sealed.Request.Git, sealed.Request.Source)
			}
			if tc.ref != "" && sealed.Request.Git.Ref != tc.ref {
				t.Fatalf("sealed ref = %q, want %q", sealed.Request.Git.Ref, tc.ref)
			}
			if tc.code == "OLD" {
				submitted, err := prepareNativeTrigger(t.Context(), triggerFlags{pipeline: "deploy-prod", profile: "prod", ref: "HEAD", pipelineRef: "OLD"})
				if err != nil {
					t.Fatalf("native split trigger inspection: %v", err)
				}
				if submitted.Request.Git.SHA != head || submitted.Request.Source.Ref != old {
					t.Fatalf("split trigger changed revisions: %+v", submitted.Request)
				}
				projection, err := source.ForRequest(runspec.SealedRequest{Request: submitted.Request})
				if err != nil {
					t.Fatal(err)
				}
				options, err := hostSourceOptions(home, os.Environ(), secrets.NewMasker(), true)
				if err != nil {
					t.Fatal(err)
				}
				options.SDK = ""
				projection.LocalCheckout, projection.RemoteURL, projection.CommittedCheckout = repo, "", true
				hosted, err := source.Acquire(t.Context(), projection, options)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := hosted.Close(); err != nil {
						t.Error(err)
					}
				}()
				sessions := nodehost.ProtocolSessionConfig{Environments: nodehost.SDKEnvironment{Base: procenv.Base{Masker: options.Base.Masker}}}
				planner := nodehost.SDKPlanner{Start: sessions.StartPlanning, EnsureEngine: options.Engines.Ensure, Masker: options.Base.Masker, Log: func(context.Context, nodewire.FrameLog) error { return nil }}
				selected, err := planner.PrepareCheckout(t.Context(), nodehost.CheckoutPlanningInput{Request: runspec.SealedRequest{RunID: "trigger", Request: submitted.Request}, Entry: hosted, Project: []byte("pipelines:\n  - name: deploy-prod\n    entrypoint: HEADEntry\n"), Runner: nodewire.RunnerIdentity{Name: "runner", Type: "runner", Labels: []string{}}})
				if err != nil {
					t.Fatal(err)
				}
				plan, err := selected.Plan(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(plan), "deploy-prod-OLD-HEAD") {
					t.Fatalf("remote hosting disagrees with inspection: %s", plan)
				}
			}
			retained, err := source.ForRequest(sealed)
			if err != nil {
				t.Fatal(err)
			}
			options, err := hostSourceOptions(home, os.Environ(), secrets.NewMasker(), true)
			if err != nil {
				t.Fatal(err)
			}
			options.SDK = ""
			entry, err := source.Acquire(t.Context(), retained, options)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := entry.Close(); err != nil {
					t.Error(err)
				}
			}()
			inspected, err := inspectTriggerSource(t.Context(), preparedTriggerSource{pipeline: "deploy-prod", git: sealed.Request.Git, source: sealed.Request.Source}, os.Environ(), options)
			if err != nil {
				t.Fatal(err)
			}
			pipeline, ok := inspected.Declarations().Pipeline(tc.entry)
			if !ok || pipeline.Help != codeRevisionForTest(tc.pipelineSHA, head)+"/"+tc.execution {
				t.Fatalf("inspection did not use hosting acquisition: %+v %v", inspected, err)
			}
			processes := nodehost.ProtocolSessionConfig{Environments: nodehost.SDKEnvironment{Base: options.Base, Snapshots: snapshots}}
			planner := nodehost.SDKPlanner{Start: processes.StartPlanning, EnsureEngine: options.Engines.Ensure, Masker: options.Base.Masker, Log: func(context.Context, nodewire.FrameLog) error { return nil }}
			codeRevision := "OLD"
			if tc.pipelineSHA == head {
				codeRevision = "HEAD"
			}
			planned, err := planner.Prepare(t.Context(), nodehost.PlanningProcessInput{Entry: entry, Entrypoint: sealed.Request.Source.Entrypoint, Environment: sealed.Request.Env, Run: nodewire.RunContext{RunID: "selected", Pipeline: "deploy-prod"}, Runner: nodewire.RunnerIdentity{Name: "local", Type: "local", Labels: []string{}}}, nodehost.PlanningInput{})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := planned.Plan(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var plan nodewire.PlanDoc
			if err := json.Unmarshal(raw, &plan); err != nil {
				t.Fatal(err)
			}
			want := "deploy-prod-" + codeRevision + "-" + tc.execution
			if len(plan.Jobs) != 1 || plan.Jobs[0].ID != want {
				t.Fatalf("wrong code/execution revision: %s, want %s", raw, want)
			}
		})
	}
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "pipelines:\n  - name: deploy-prod\n    entrypoint: HEADEntry\n    source: OLD\n", 0o600)
	var inspectionErr error
	described := captureStdout(t, func() {
		inspectionErr = runSparkwing([]string{"pipeline", "show", "--pipeline=deploy-prod", "-o=json"})
	})
	var schema nodewire.PipelineDescription
	if inspectionErr != nil || json.Unmarshal([]byte(described), &schema) != nil || schema.Help != "OLD/DIRTY" {
		t.Fatalf("public describe selected wrong code: %s %v", described, inspectionErr)
	}
	preview := captureStdout(t, func() {
		inspectionErr = runSparkwing([]string{"pipeline", "plan", "--pipeline=deploy-prod", "-o=json"})
	})
	var plan planPreviewDoc
	if inspectionErr != nil || json.Unmarshal([]byte(preview), &plan) != nil || len(plan.Jobs) != 1 || plan.Jobs[0].ID != "deploy-prod-OLD-DIRTY" {
		t.Fatalf("public preview selected wrong code: %s %v", preview, inspectionErr)
	}
}

func codeRevisionForTest(sha, head string) string {
	if sha == head {
		return "HEAD"
	}
	return "OLD"
}

func TestLocalRunOutsideGitSaysToInitializeTheRepository(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	acquire := func() error {
		t.Helper()
		_, err := source.PrepareCheckout(t.Context(), source.Spec{RepoKey: "local:project", LocalCheckout: root, PipelineDir: ".sparkwing"},
			source.Options{Workspace: t.TempDir(), GitAccess: source.GitAccessOwner, Base: procenv.Base{Local: true, Masker: secrets.NewMasker()}})
		if err == nil {
			t.Fatal("source acquisition outside git succeeded")
		}
		return err
	}
	refusal := root + " is not a git repository; run `git init`, commit the project, then retry this run"
	outside := acquire()
	other := errors.New("pipeline release is pinned")
	for _, tc := range []struct {
		name, directory string
		failure         error
		want            string
	}{
		{"outside git", root, outside, refusal},
		{"inside git", initSnapshotRepo(t), outside, outside.Error()},
		{"unrelated failure", root, other, other.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := explainOutsideGit(t.Context(), tc.directory, tc.failure); got.Error() != tc.want {
				t.Fatalf("explained failure = %v, want %q", got, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, stub, want string }{
		{"translated git", `if [ "$LC_ALL" = C ]; then echo "fatal: not a git repository" >&2; else echo "fatal: kein Git-Repository" >&2; fi`, refusal},
		{"repository of another user", `echo "fatal: detected dubious ownership in repository" >&2`, outside.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skip("the stub git is a shell script")
			}
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+tc.stub+"\nexit 128\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("LC_ALL", "de_DE.UTF-8")
			if got := explainOutsideGit(t.Context(), root, acquire()); got.Error() != tc.want {
				t.Fatalf("explained failure = %v, want %q", got, tc.want)
			}
		})
	}
}

func TestLocalRunRecordsTheCheckedOutBranch(t *testing.T) {
	repo := initSnapshotRepo(t)
	runSnapshotGit(t, repo, "symbolic-ref", "HEAD", "refs/heads/trunk")
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "pipelines:\n  - name: ci\n    entrypoint: CI\n", 0o600)
	runSnapshotGit(t, repo, "add", ".")
	runSnapshotGit(t, repo, "commit", "-qm", "pipeline")
	runSnapshotGit(t, repo, "tag", "release")
	directory := filepath.Join(repo, ".sparkwing")
	refFor := func(flags runFlags) string {
		t.Helper()
		selected, err := selectLocalRunSource(t.Context(), t.TempDir(), directory, "ci", flags, os.Environ(), secrets.NewMasker())
		if err != nil {
			t.Fatal(err)
		}
		if err := selected.execution.Close(); err != nil {
			t.Fatal(err)
		}
		return selected.git.Ref
	}
	if got := refFor(runFlags{}); got != "trunk" {
		t.Fatalf("working-tree run on trunk recorded ref %q", got)
	}
	if got := refFor(runFlags{ref: "release"}); got != "release" {
		t.Fatalf("--ref release recorded ref %q", got)
	}
	runSnapshotGit(t, repo, "checkout", "-q", "--detach")
	if got := refFor(runFlags{}); got != "" {
		t.Fatalf("detached run recorded ref %q", got)
	}
}

func TestLocalRunSelectsExactCommitAndKeepsBranch(t *testing.T) {
	t.Parallel()

	repo := initSnapshotRepo(t)
	dir := filepath.Join(repo, ".sparkwing")
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "pipelines:\n  - name: check\n    entrypoint: Check\n", 0o600)
	writeSnapshotFile(t, repo, "revision.txt", "pushed", 0o600)
	runSnapshotGit(t, repo, "add", ".")
	runSnapshotGit(t, repo, "commit", "-qm", "pushed commit")
	commit := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "HEAD"))
	runSnapshotGit(t, repo, "checkout", "-qb", "feature")
	writeSnapshotFile(t, repo, "revision.txt", "newer", 0o600)
	runSnapshotGit(t, repo, "commit", "-qam", "newer commit")

	inv, err := clisurface.Parse("sparkwing", []string{"run", "check", "--ref", "feature", "--commit", commit})
	if err != nil {
		t.Fatal(err)
	}
	flags, _ := runFlagsFromInvocation(inv)
	selection, err := selectLocalRunSource(t.Context(), t.TempDir(), dir, "check", flags, os.Environ(), secrets.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := selection.execution.Close(); err != nil {
			t.Error(err)
		}
	})
	if selection.git.SHA != commit || selection.git.Ref != "feature" ||
		selection.source.Ref != commit || !selection.source.CommittedCheckout || selection.source.WorkingTree {
		t.Fatalf("selection git=%+v source=%+v, want committed %s on feature", selection.git, selection.source, commit)
	}
	data, err := os.ReadFile(filepath.Join(selection.execution.CheckoutDirectory(), "revision.txt"))
	if err != nil || string(data) != "pushed" {
		t.Fatalf("selected checkout revision = %q, error=%v", data, err)
	}
}

func TestLocalRunCommitDoesNotResolveAnObjectOtherThanTheNamedCommit(t *testing.T) {
	t.Parallel()

	repo := initSnapshotRepo(t)
	dir := filepath.Join(repo, ".sparkwing")
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "pipelines:\n  - name: check\n    entrypoint: Check\n", 0o600)
	runSnapshotGit(t, repo, "add", ".")
	runSnapshotGit(t, repo, "commit", "-qm", "accepted commit")
	runSnapshotGit(t, repo, "tag", "-am", "release", "release")
	commit := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "HEAD"))
	tag := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "release^{tag}"))

	for _, test := range []struct{ name, id, want string }{
		{"abbreviated commit", commit[:12], "--commit requires a full commit ID"},
		{"annotated tag object", tag, "--commit must name a commit object"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := selectLocalRunSource(t.Context(), t.TempDir(), dir, "check",
				runFlags{ref: "release", commit: test.id}, os.Environ(), secrets.NewMasker())
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), test.id) {
				t.Fatalf("commit selection = %v, want %q and the value", err, test.want)
			}
		})
	}
}

func TestRetryRefusesARunStartedWithUncommittedChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	excludes := filepath.Join(t.TempDir(), "excludes")
	if err := os.WriteFile(excludes, []byte("editor.swp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".gitconfig"), []byte("[core]\n\texcludesFile = "+filepath.ToSlash(excludes)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	controller, err := client.NewEngineClient(productionLocalPolicyClient(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		edit   func(t *testing.T, repo string)
		flags  runFlags
		refuse bool
	}{
		{name: "clean", edit: func(*testing.T, string) {}},
		{name: "ignored file", edit: func(t *testing.T, repo string) { writeSnapshotFile(t, repo, "build.log", "x", 0o600) }},
		{name: "globally ignored file", edit: func(t *testing.T, repo string) { writeSnapshotFile(t, repo, "editor.swp", "x", 0o600) }},
		{name: "committed --ref", flags: runFlags{ref: "HEAD"}, edit: func(t *testing.T, repo string) { writeSnapshotFile(t, repo, "code.txt", "edited", 0o600) }},
		{name: "unstaged", refuse: true, edit: func(t *testing.T, repo string) { writeSnapshotFile(t, repo, "code.txt", "edited", 0o600) }},
		{name: "staged", refuse: true, edit: func(t *testing.T, repo string) {
			writeSnapshotFile(t, repo, "code.txt", "edited", 0o600)
			runSnapshotGit(t, repo, "add", "code.txt")
		}},
		{name: "deleted", refuse: true, edit: func(t *testing.T, repo string) {
			if err := os.Remove(filepath.Join(repo, "code.txt")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "untracked", refuse: true, edit: func(t *testing.T, repo string) {
			runSnapshotGit(t, repo, "config", "status.showUntrackedFiles", "no")
			writeSnapshotFile(t, repo, "new/extra.txt", "x", 0o600)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := initSnapshotRepo(t)
			writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "pipelines:\n  - name: ci\n    entrypoint: CI\n", 0o600)
			writeSnapshotFile(t, repo, ".gitignore", "*.log\n", 0o600)
			writeSnapshotFile(t, repo, "code.txt", "committed", 0o600)
			runSnapshotGit(t, repo, "add", ".")
			runSnapshotGit(t, repo, "commit", "-qm", "pipeline")
			tc.edit(t, repo)
			selected, err := selectLocalRunSource(t.Context(), t.TempDir(), filepath.Join(repo, ".sparkwing"), "ci", tc.flags, os.Environ(), secrets.NewMasker())
			if err != nil {
				t.Fatal(err)
			}
			if err := selected.execution.Close(); err != nil {
				t.Fatal(err)
			}
			sha := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "HEAD"))
			selected.git.SHA, selected.source.Ref = sha, sha
			run, err := controller.CreateRun(t.Context(), controllerwire.CreateRunRequest{IdempotencyKey: tc.name, Request: runspec.Request{
				Version: 1, Team: "default", Pipeline: "ci", Mode: runspec.IntakeExecute, Dispatch: runspec.DispatchHost, Origin: runspec.OriginLocal, Git: selected.git, Source: selected.source,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := controller.Cancel(t.Context(), run.RunID, controllerwire.CancelRequest{}); err != nil {
				t.Fatal(err)
			}
			_, err = controller.Retry(t.Context(), run.RunID, controllerwire.RetryRequest{Mode: "all", IdempotencyKey: tc.name + " retry"})
			if !tc.refuse {
				if err != nil {
					t.Fatalf("retry refused: %v", err)
				}
				return
			}
			var refused *apierr.Error
			if !errors.As(err, &refused) || refused.Code != apierr.BadRequest || !strings.Contains(refused.Message, run.RunID+" started from a checkout with uncommitted changes") || !strings.Contains(refused.Message, "start a new run with `sparkwing run ci` and the same arguments") {
				t.Fatalf("retry of a run with uncommitted changes = %v; want a refusal naming the changes and a new run", err)
			}
		})
	}
}
