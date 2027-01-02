//go:build unix

package nodehost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

func requireRefusedBeforeScheduling(t *testing.T, f *ownerFixture, h OwnerHost, in RunInput) {
	t.Helper()
	scheduled := 0
	project := h.Project
	h.Project = func(snapshot store.RunSnapshot) (store.ScheduleSnapshot, error) {
		scheduled++
		return project(snapshot)
	}
	_, err := h.Run(t.Context(), in)
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("err = %v", err)
	}
	// safety: like a failed second acquire, the refusal leaves an accepted run neither started nor finished.
	if scheduled != 0 || slices.Contains(f.trace, "start") || f.finished.Transition.RunID != "" {
		t.Fatalf("scheduled=%d trace=%v finished=%+v", scheduled, f.trace, f.finished)
	}
}

func TestOwnerRefusesAnotherProgramOnItsSecondAcquire(t *testing.T) {
	f, host, input := newOwnerFixture(t, false)
	root, sha := hostSourceCheckout(t)
	request := &f.snapshot.Run.Request.Request
	request.Source = runspec.Source{CommittedCheckout: true, Entrypoint: ".", Location: runspec.SourceLocation{LocalCheckout: root, PipelineDir: "."}}
	request.Git.SHA, request.Git.Repository.Key = sha, "example.com/acme/repo"
	captured := []string{"PATH=" + os.Getenv("PATH")}
	snapshots, err := NewFileEnvironmentSnapshots(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if request.Env, err = snapshots.Capture(t.Context(), captured); err != nil {
		t.Fatal(err)
	}
	host.Snapshots = snapshots
	if input.SealedRequest, err = json.Marshal(request); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	resolved := engine.Resolved{Identity: engineid.Identity{Version: "v1.0.0", ManifestDigest: "verified", Pin: engineid.Pin{SDK: engineid.GoSDK, Version: "v1.0.0"}}, Executable: exe, Target: releaseasset.Target{Binary: releaseasset.Sparkwing, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}}
	prepare := host.Prepare
	host.Prepare = func(ctx context.Context, in RunInput, entry *source.Entry) (OwnerPlanning, error) {
		planning, err := prepare(ctx, in, entry)
		planning.Resolved.Engine = entry.Engine.Identity
		return planning, err
	}
	installs, workspace := 0, t.TempDir()
	host.Acquire = nil
	host.Source = source.Options{
		Workspace: workspace, RunRoot: filepath.Join(workspace, "runs"),
		Engines: &ownerSourceEngine{claimEngine: claimEngine{resolved: resolved}}, Target: resolved.Target, SDK: engineid.GoSDK,
		Base: procenv.Base{Local: true, Captured: captured}, BuildEnvironment: sourcetest.BuildEnvironment,
		ReadPin: func(string, engineid.SDKKind) (engineid.Pin, error) { return resolved.Identity.Pin, nil },
		InstallSDK: func(_ context.Context, _ engine.Resolved, request engine.SDKInstallRequest) (engine.SDKCommand, error) {
			installs++
			return engine.SDKCommand{
				Directory: filepath.Join(request.Directory, request.PipelineDir), Command: []string{"SDK-entry"},
				Code: json.RawMessage(fmt.Sprintf(`{"measure":"a/b/c/%d"}`, installs)),
			}, nil
		},
	}
	requireRefusedBeforeScheduling(t, f, host, input)
	if installs != 2 {
		t.Fatalf("installs = %d", installs)
	}
}

func TestOwnerRefusesAnotherProgramOnResume(t *testing.T) {
	f, h, in := newOwnerFixture(t, true)
	f.snapshot.Run.Spec.Resolved.Code = &runspec.CodeName{Name: "name", Measure: "a/b/c/e"}
	accepted, err := ownerAccepted(f.snapshot.Run)
	if err != nil {
		t.Fatal(err)
	}
	in.Accepted = &accepted
	acquire := h.Acquire
	h.Acquire = func(ctx context.Context, run RunInput) (*source.Entry, error) {
		entry, err := acquire(ctx, run)
		entry.Code = json.RawMessage(codeTestMeasure)
		return entry, err
	}
	requireRefusedBeforeScheduling(t, f, h, in)
}
