package source_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/source/sourcetest"
)

//sparkwing:critical
func TestRunJobsShareCommittedCheckoutAcrossClaims(t *testing.T) {
	repo, sha := sourcetest.Repository(t)
	workspace := t.TempDir()
	spec := source.Spec{RepoKey: "local:fixture", LocalCheckout: repo, SHA: sha, CommittedCheckout: true}
	acquire := func(run string) *source.Entry {
		t.Helper()
		options := source.Options{Workspace: workspace, RunRoot: filepath.Join(workspace, "runs"), Run: run, Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment}
		entry, err := source.PrepareCheckout(t.Context(), spec, options)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	owner := acquire("run-a")
	built := filepath.Join(owner.CheckoutDirectory(), "_build", "tool")
	if err := os.MkdirAll(filepath.Dir(built), 0o700); err != nil {
		t.Fatal(err)
	}
	sourcetest.Write(t, built, "built by an earlier job\n")

	claimed := acquire("run-a")
	if claimed.CheckoutDirectory() != owner.CheckoutDirectory() {
		t.Fatalf("a claimed job of the run got its own checkout %s, not the run's %s", claimed.CheckoutDirectory(), owner.CheckoutDirectory())
	}
	other := acquire("run-b")
	if other.CheckoutDirectory() == owner.CheckoutDirectory() {
		t.Fatal("another run joined this run's checkout")
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(built); err != nil {
		t.Fatalf("the run's checkout lost an earlier job's output while a job still held it: %v", err)
	}
	if err := claimed.Close(); err != nil {
		t.Fatal(err)
	}
	reclaimed := acquire("run-a")
	if _, err := os.Stat(filepath.Join(reclaimed.CheckoutDirectory(), "_build", "tool")); err != nil {
		t.Fatalf("the next claim lost an earlier job's output: %v", err)
	}
	if err := reclaimed.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentJobsOfARunMaterializeOneCheckout(t *testing.T) {
	repo, sha := sourcetest.Repository(t)
	workspace := t.TempDir()
	spec := source.Spec{RepoKey: "local:fixture", LocalCheckout: repo, SHA: sha, CommittedCheckout: true}
	options := source.Options{Workspace: workspace, RunRoot: filepath.Join(workspace, "runs"), Run: "run-a", Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment}
	entries := make([]*source.Entry, 8)
	failures := make([]error, len(entries))
	var started sync.WaitGroup
	for index := range entries {
		started.Go(func() { entries[index], failures[index] = source.PrepareCheckout(t.Context(), spec, options) })
	}
	started.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries[1:] {
		if entry.CheckoutDirectory() != entries[0].CheckoutDirectory() || entry.Directory != entries[0].Directory {
			t.Fatalf("jobs of one run acquired %s and %s", entries[0].CheckoutDirectory(), entry.CheckoutDirectory())
		}
	}
	for _, entry := range entries {
		if err := entry.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if remaining, err := os.ReadDir(filepath.Join(workspace, "runs", "run-a")); err != nil || len(remaining) != 2 {
		t.Fatalf("workspace has %d entries, want one job and one pipeline checkout: %v", len(remaining), err)
	}
}

func TestCommittedRunRequiresRetainedPipelineWhenOriginalIsGone(t *testing.T) {
	repo, sha := sourcetest.Repository(t)
	workspace := t.TempDir()
	spec := source.Spec{RepoKey: "local:fixture", LocalCheckout: repo, SHA: sha, CommittedCheckout: true}
	options := source.Options{
		Workspace: workspace, RunRoot: filepath.Join(workspace, "runs"), Run: "run-a",
		Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment,
	}
	entry, err := source.PrepareCheckout(t.Context(), spec, options)
	if err != nil {
		t.Fatal(err)
	}
	job := entry.CheckoutDirectory()
	sourcetest.Write(t, filepath.Join(job, ".sparkwing", "job-only.txt"), "job output")
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(repo, repo+"-moved"); err != nil {
		t.Fatal(err)
	}

	entry, err = source.PrepareCheckout(t.Context(), spec, options)
	if err != nil {
		t.Fatal(err)
	}
	if entry.CheckoutDirectory() != job || entry.Directory == filepath.Join(job, ".sparkwing") {
		t.Fatal("recovery did not preserve the job checkout and separate pipeline source")
	}
	if _, err := os.Stat(filepath.Join(entry.Directory, "job-only.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("job output leaked into the retained pipeline checkout: %v", err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(options.RunRoot, options.Run, "pipeline-source")); err != nil {
		t.Fatal(err)
	}
	if entry, err := source.PrepareCheckout(t.Context(), spec, options); entry != nil || err == nil || !strings.Contains(err.Error(), "prepare accepted pipeline checkout") {
		t.Fatalf("reacquisition with only a writable job checkout returned entry=%v, error=%v", entry, err)
	}
}

func TestCommittedRunKeepsSeparatePipelineRevision(t *testing.T) {
	repo, pipeline := sourcetest.Repository(t)
	sourcetest.Write(t, filepath.Join(repo, "source.txt"), "source revision\n")
	sourcetest.Git(t, repo, "add", ".")
	sourcetest.Git(t, repo, "commit", "-qm", "source revision")
	commit := sourcetest.Git(t, repo, "rev-parse", "HEAD")
	workspace := t.TempDir()
	spec := source.Spec{
		RepoKey: "local:fixture", LocalCheckout: repo, SHA: commit, PipelineSHA: pipeline, CommittedCheckout: true,
	}
	options := source.Options{
		Workspace: workspace, Run: "run-a", RunRoot: filepath.Join(workspace, "runs"),
		Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment,
	}
	acquire := func() *source.Entry {
		t.Helper()
		entry, err := source.PrepareCheckout(t.Context(), spec, options)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	first := acquire()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(repo, repo+"-moved"); err != nil {
		t.Fatal(err)
	}
	later := acquire()
	t.Cleanup(func() {
		if err := later.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(filepath.Join(later.CheckoutDirectory(), "source.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(later.Directory, "source.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pipeline checkout contains the later source revision: %v", err)
	}
}

func TestRunCheckoutRejectsTagObjectAsSealedCommit(t *testing.T) {
	repo, sha := sourcetest.Repository(t)
	sourcetest.Git(t, repo, "tag", "-am", "annotated", "fixture-tag")
	tag := sourcetest.Git(t, repo, "rev-parse", "fixture-tag^{tag}")
	workspace := t.TempDir()
	runs := filepath.Join(workspace, "runs")
	entry, err := source.PrepareCheckout(t.Context(), source.Spec{
		RepoKey: "local:fixture", LocalCheckout: repo, SHA: tag, CommittedCheckout: true,
	}, source.Options{
		Workspace: workspace, Run: "run-a", RunRoot: runs,
		Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment,
	})
	if err == nil {
		_ = entry.Close()
		t.Fatal("run checkout accepted an annotated tag object as a sealed commit")
	}
	if want := "HEAD " + sha + " differs from the selected commit " + tag; !strings.Contains(err.Error(), want) {
		t.Fatalf("refusal = %v, want %q", err, want)
	}
	if _, err := os.Stat(filepath.Join(runs, "run-a", "committed-source")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid checkout was published: %v", err)
	}
}

func TestDamagedRunCheckoutRefusalSaysWhatWasFound(t *testing.T) {
	repo, sha := sourcetest.Repository(t)
	workspace := t.TempDir()
	runs := filepath.Join(workspace, "runs")
	prepare := func() (*source.Entry, error) {
		return source.PrepareCheckout(t.Context(), source.Spec{
			RepoKey: "local:fixture", LocalCheckout: repo, SHA: sha, CommittedCheckout: true,
		}, source.Options{
			Workspace: workspace, Run: "run-a", RunRoot: runs,
			Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment,
		})
	}
	entry, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	accepted := filepath.Join(runs, "run-a", "committed-source", "accepted-commit")
	other := strings.Repeat("a", 40)
	for held, wants := range map[string][]string{"half a com": {accepted}, other: {other, sha}} {
		if err := os.WriteFile(accepted, []byte(held), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := prepare()
		if err == nil {
			t.Fatalf("checkout recording %q was accepted", held)
		}
		for _, want := range wants {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q lacks %s", err, want)
			}
		}
	}
}
