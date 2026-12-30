package source_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/source/sourcetest"
)

type retryFixture struct {
	repo, sha string
	options   source.Options
}

func newRetryFixture(t *testing.T) retryFixture {
	t.Helper()
	repo, _ := sourcetest.Repository(t)
	sourcetest.Write(t, filepath.Join(repo, "code.txt"), "committed")
	sourcetest.Write(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	sourcetest.Git(t, repo, "add", ".")
	sourcetest.Git(t, repo, "commit", "-qm", "code")
	sourcetest.Write(t, filepath.Join(repo, "ignored.log"), "ignored")
	workspace := t.TempDir()
	return retryFixture{repo: repo, sha: sourcetest.Git(t, repo, "rev-parse", "HEAD"), options: source.Options{Workspace: workspace, RunRoot: filepath.Join(workspace, "runs"), Base: procenv.Base{Local: true, Captured: sourcetest.Environment(t)}, BuildEnvironment: sourcetest.BuildEnvironment}}
}

func (f retryFixture) edit(t *testing.T) {
	t.Helper()
	sourcetest.Write(t, filepath.Join(f.repo, "code.txt"), "edited")
}

func (f retryFixture) read(t *testing.T, run string, lineage runspec.Lineage) (code, checkout string, inPlace bool) {
	t.Helper()
	options := f.options
	options.Run, options.Lineage = run, lineage
	entry, err := source.PrepareCheckout(t.Context(), source.Spec{RepoKey: "local:fixture", LocalCheckout: f.repo, SHA: f.sha}, options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := entry.Close(); err != nil {
			t.Error(err)
		}
	}()
	body, err := os.ReadFile(filepath.Join(entry.CheckoutDirectory(), "code.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(filepath.Join(entry.CheckoutDirectory(), "ignored.log"))
	return string(body), entry.CheckoutDirectory(), err == nil
}

func TestRetryReadsTheCheckoutInPlaceOnlyWhileItHoldsTheRecordedCommit(t *testing.T) {
	retry := runspec.Lineage{RetryOf: "original"}
	for _, tc := range []struct {
		name    string
		lineage runspec.Lineage
		change  func(t *testing.T, f retryFixture)
		code    string
		inPlace bool
	}{
		{name: "first run, edited", change: func(t *testing.T, f retryFixture) { f.edit(t) }, code: "edited", inPlace: true},
		{name: "retry, clean", lineage: retry, change: func(*testing.T, retryFixture) {}, code: "committed", inPlace: true},
		{name: "retry, unstaged", lineage: retry, change: func(t *testing.T, f retryFixture) { f.edit(t) }, code: "committed"},
		{name: "retry, staged", lineage: retry, change: func(t *testing.T, f retryFixture) {
			f.edit(t)
			sourcetest.Git(t, f.repo, "add", ".")
		}, code: "committed"},
		{name: "retry, untracked", lineage: retry, change: func(t *testing.T, f retryFixture) {
			sourcetest.Write(t, filepath.Join(f.repo, "new.txt"), "new")
		}, code: "committed"},
		{name: "retry, new commit", lineage: retry, change: func(t *testing.T, f retryFixture) {
			f.edit(t)
			sourcetest.Git(t, f.repo, "commit", "-qam", "edited")
		}, code: "committed"},
		{name: "retry, unreadable status", lineage: retry, change: func(t *testing.T, f retryFixture) {
			sourcetest.Write(t, filepath.Join(f.repo, ".git", "index"), "damaged")
		}, code: "committed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRetryFixture(t)
			tc.change(t, f)
			// safety: planning prepares the source before the run is accepted, jobs prepare it afterwards.
			for _, run := range []string{"", "run-a"} {
				if code, _, inPlace := f.read(t, run, tc.lineage); code != tc.code || inPlace != tc.inPlace {
					t.Errorf("run %q read %q with in-place=%t, want %q with in-place=%t", run, code, inPlace, tc.code, tc.inPlace)
				}
			}
		})
	}
}

func TestEveryJobOfARetryReadsOneSource(t *testing.T) {
	retry := runspec.Lineage{RetryOf: "original"}
	child := runspec.Lineage{ParentRunID: "run-a"}
	t.Run("in place after a job wrote a file", func(t *testing.T) {
		f := newRetryFixture(t)
		_, first, _ := f.read(t, "run-a", retry)
		sourcetest.Write(t, filepath.Join(f.repo, "made.txt"), "made by the first job")
		for run, lineage := range map[string]runspec.Lineage{"run-a": retry, "child": child} {
			if _, next, inPlace := f.read(t, run, lineage); !inPlace || next != first {
				t.Errorf("%s moved from %s to %s", run, first, next)
			}
		}
	})
	t.Run("recorded commit after the edit is undone", func(t *testing.T) {
		f := newRetryFixture(t)
		f.edit(t)
		_, first, _ := f.read(t, "run-a", retry)
		if code, _, inPlace := f.read(t, "child", child); code != "committed" || inPlace {
			t.Errorf("the retry's child read %q with in-place=%t, want its parent's commit", code, inPlace)
		}
		sourcetest.Write(t, filepath.Join(f.repo, "code.txt"), "committed")
		if _, next, _ := f.read(t, "run-a", retry); next != first {
			t.Errorf("the next job moved from %s to %s", first, next)
		}
	})
	t.Run("recorded commit after it is checked out again and edited", func(t *testing.T) {
		f := newRetryFixture(t)
		sourcetest.Git(t, f.repo, "commit", "-q", "--allow-empty", "-m", "next")
		_, first, _ := f.read(t, "run-a", retry)
		sourcetest.Git(t, f.repo, "reset", "-q", "--hard", f.sha)
		f.edit(t)
		if code, next, _ := f.read(t, "run-a", retry); code != "committed" || next != first {
			t.Errorf("the next job read %q and moved from %s to %s", code, first, next)
		}
	})
	t.Run("child of a first run", func(t *testing.T) {
		f := newRetryFixture(t)
		f.edit(t)
		if code, _, inPlace := f.read(t, "child", child); code != "edited" || !inPlace {
			t.Errorf("child read %q with in-place=%t, want the live checkout", code, inPlace)
		}
		if _, err := os.Stat(f.options.RunRoot); !os.IsNotExist(err) {
			t.Errorf("a first run stored a choice of source: %v", err)
		}
	})
}

func TestUncommittedChangesSeesASubmoduleThatGitIsToldToIgnore(t *testing.T) {
	module, _ := sourcetest.Repository(t)
	repo, _ := sourcetest.Repository(t)
	sourcetest.Git(t, repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", module, "module")
	sourcetest.Git(t, repo, "config", "-f", ".gitmodules", "submodule.module.ignore", "all")
	sourcetest.Git(t, repo, "add", ".")
	sourcetest.Git(t, repo, "commit", "-qm", "module")
	sourcetest.Git(t, repo, "config", "diff.ignoreSubmodules", "all")
	for _, edited := range []bool{false, true} {
		if edited {
			sourcetest.Write(t, filepath.Join(repo, "module", ".sparkwing", "pipeline.go"), "package edited\n")
		}
		if changed, err := source.UncommittedChanges(t.Context(), sourcetest.Environment(t), repo); err != nil || changed != edited {
			t.Errorf("submodule edited=%t: changed=%t, %v", edited, changed, err)
		}
	}
}
