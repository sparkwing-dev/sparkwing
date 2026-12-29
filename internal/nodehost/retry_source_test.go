package nodehost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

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

type unusedEngines struct{ source.EngineResolver }
