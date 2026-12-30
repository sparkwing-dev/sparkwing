package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/releaseasset"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/source/sourcetest"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func TestRetryPreparesTheRecordedCommitAfterTheCheckoutWasEdited(t *testing.T) {
	stop := errors.New("source read")
	setup := func(t *testing.T, row *store.RunRow, options *source.Options, retry bool) {
		repo, _ := sourcetest.Repository(t)
		sourcetest.Write(t, filepath.Join(repo, "code.txt"), "committed")
		sourcetest.Git(t, repo, "add", ".")
		sourcetest.Git(t, repo, "commit", "-qm", "code")
		sha := sourcetest.Git(t, repo, "rev-parse", "HEAD")
		sourcetest.Write(t, filepath.Join(repo, "code.txt"), "edited")
		request := &row.Request.Request
		request.Git = runspec.Git{SHA: sha, Repository: runspec.Repository{Key: "local:fixture"}}
		request.Source = runspec.Source{WorkingTree: true, Ref: sha, Location: runspec.SourceLocation{LocalCheckout: repo, PipelineDir: ".sparkwing"}}
		captured := sourcetest.Environment(t)
		values, err := capturedValues(captured)
		if err != nil {
			t.Fatal(err)
		}
		if request.Env, err = runspec.EnvironmentDigest(values, "5555555555555555555555555555555555555555555555555555555555555555"); err != nil {
			t.Fatal(err)
		}
		if retry {
			row.Lineage.RetryOf = "original"
		}
		workspace := t.TempDir()
		options.Workspace, options.RunRoot = workspace, filepath.Join(workspace, "runs")
		options.Base = procenv.Base{Local: true, Captured: captured}
	}
	check := func(t *testing.T, got string, retry bool) {
		t.Helper()
		want := "edited"
		if retry {
			want = "committed"
		}
		if got != want {
			t.Fatalf("prepared source holds %q, want %q", got, want)
		}
	}
	for name, retry := range map[string]bool{"first run": false, "retry": true} {
		t.Run("owner/"+name, func(t *testing.T) {
			state, host, input := newOwnerFixture(t, false)
			setup(t, &state.snapshot.Run, &host.Source, retry)
			var got string
			host.Acquire, host.Source.Engines = nil, unusedEngines{}
			host.Source.Target, host.Source.SDK = releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: "linux", GOARCH: "amd64"}, engineid.GoSDK
			host.Source.ReadPin = func(directory string, _ engineid.SDKKind) (engineid.Pin, error) {
				body, err := os.ReadFile(filepath.Join(directory, "..", "code.txt"))
				got = string(body)
				return engineid.Pin{}, errors.Join(stop, err)
			}
			if _, err := host.acquire(t.Context(), input, state.snapshot.Run); !errors.Is(err, stop) {
				t.Fatal(err)
			}
			check(t, got, retry)
		})
		t.Run("job/"+name, func(t *testing.T) {
			input, state, host, _ := claimedNodeFixture(t)
			setup(t, &state.run, &host.Source, retry)
			state.run.Spec.Request.Request = state.run.Request.Request
			body, err := json.Marshal(state.run.Spec)
			if err != nil {
				t.Fatal(err)
			}
			input.Accepted.Spec = body
			var got string
			host.Acquire = func(ctx context.Context, spec source.Spec, options source.Options) (*source.Entry, error) {
				entry, err := source.PrepareCheckout(ctx, spec, options)
				if err != nil {
					return nil, err
				}
				body, err := os.ReadFile(filepath.Join(entry.CheckoutDirectory(), "code.txt"))
				got = string(body)
				return nil, errors.Join(stop, err, entry.Close())
			}
			if err := host.Execute(t.Context(), input); err == nil || got == "" {
				t.Fatalf("job prepared no source: %v", err)
			}
			check(t, got, retry)
		})
	}
}

func TestOwnerStoresARetrysSourceBeforeItsFirstJob(t *testing.T) {
	state, host, input := newOwnerFixture(t, false)
	repo, sha := sourcetest.Repository(t)
	captured := sourcetest.Environment(t)
	values, err := capturedValues(captured)
	if err != nil {
		t.Fatal(err)
	}
	request := &state.snapshot.Run.Request.Request
	if request.Env, err = runspec.EnvironmentDigest(values, strings.Repeat("5", 64)); err != nil {
		t.Fatal(err)
	}
	request.Git = runspec.Git{SHA: sha, Repository: runspec.Repository{Key: "local:fixture"}}
	request.Source = runspec.Source{WorkingTree: true, Ref: sha, Location: runspec.SourceLocation{LocalCheckout: repo, PipelineDir: ".sparkwing"}}
	if input.SealedRequest, err = json.Marshal(request); err != nil {
		t.Fatal(err)
	}
	state.snapshot.Run.Lineage.RetryOf = "original"
	pin := engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}
	target := releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: "linux", GOARCH: "amd64"}
	workspace := t.TempDir()
	prepare := host.Prepare
	host.Prepare = func(ctx context.Context, run RunInput, entry *source.Entry) (OwnerPlanning, error) {
		planning, err := prepare(ctx, run, entry)
		planning.Resolved.Engine = entry.Engine.Identity
		return planning, err
	}
	host.Acquire = nil
	host.Source = source.Options{
		Workspace: workspace, RunRoot: filepath.Join(workspace, "runs"), Base: procenv.Base{Local: true, Captured: captured},
		BuildEnvironment: sourcetest.BuildEnvironment, Target: target, SDK: engineid.GoSDK,
		Engines: fixedEngine{engine.Resolved{Identity: engineid.Identity{Version: "v1.0.0", ManifestDigest: "manifest", Pin: pin}, Target: target, Executable: filepath.Join(workspace, "sparkwing"), AssetDigest: "asset"}},
		ReadPin: func(string, engineid.SDKKind) (engineid.Pin, error) { return pin, nil },
		InstallSDK: func(_ context.Context, _ engine.Resolved, request engine.SDKInstallRequest) (engine.SDKCommand, error) {
			return engine.SDKCommand{Directory: filepath.Join(request.Directory, request.PipelineDir), Command: []string{"pipeline"}}, nil
		},
	}
	host.Decide = func(store.ScheduleSnapshot) store.ScheduleDecision {
		if _, err := os.Stat(filepath.Join(workspace, "runs", input.RunID, "in-place-source")); err != nil {
			t.Errorf("scheduling began before the retry stored its source: %v", err)
		}
		return store.ScheduleDecision{Outcome: "success"}
	}
	if _, err := host.Run(t.Context(), input); err != nil {
		t.Fatal(err)
	}
}

type fixedEngine struct{ resolved engine.Resolved }

func (f fixedEngine) Resolve(context.Context, engineid.Pin, releaseasset.Target) (engine.Resolved, error) {
	return f.resolved, nil
}

func (f fixedEngine) Ensure(context.Context, engineid.Identity, releaseasset.Target) (engine.Resolved, error) {
	return f.resolved, nil
}

type unusedEngines struct{ source.EngineResolver }
