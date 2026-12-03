package source_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/source/sourcetest"
)

func TestCommittedRunCheckoutAcrossProcesses(t *testing.T) {
	const (
		repoEnv      = "TEST_OVERFLOW_REPO"
		shaEnv       = "TEST_OVERFLOW_SHA"
		workspaceEnv = "TEST_OVERFLOW_WORKSPACE"
		sentinel     = "producer-output"
	)
	open := func(repo, sha, workspace string) *source.Entry {
		t.Helper()
		entry, err := source.PrepareCheckout(t.Context(), source.Spec{
			RepoKey: "local:overflow-fixture", LocalCheckout: repo, SHA: sha, CommittedCheckout: true,
		}, source.Options{
			Run: "run-overflow-fixture", Workspace: workspace, RunRoot: filepath.Join(workspace, "runs"),
			Base:             procenv.Base{Local: true, Captured: sourcetest.Environment(t)},
			BuildEnvironment: sourcetest.BuildEnvironment,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := entry.Close(); err != nil {
				t.Error(err)
			}
		})
		return entry
	}

	if repo := os.Getenv(repoEnv); repo != "" {
		accepted := os.Getenv(shaEnv)
		consumer := open(repo, accepted, os.Getenv(workspaceEnv))
		if consumer.SHA != accepted {
			t.Fatalf("consumer commit = %s, want accepted %s", consumer.SHA, accepted)
		}
		if head := sourcetest.Git(t, consumer.CheckoutDirectory(), "rev-parse", "HEAD"); head == accepted {
			t.Fatalf("consumer reset the producer's HEAD to %s", accepted)
		}
		body, err := os.ReadFile(filepath.Join(consumer.CheckoutDirectory(), sentinel))
		if err != nil {
			t.Fatalf("consumer could not read producer output from its committed checkout: %v", err)
		}
		if string(body) != sentinel {
			t.Fatalf("producer output = %q, want %q", body, sentinel)
		}
		return
	}

	repo, sha := sourcetest.Repository(t)
	workspace := t.TempDir()
	producer := open(repo, sha, workspace)
	if err := os.WriteFile(filepath.Join(producer.CheckoutDirectory(), sentinel), []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	commit := exec.CommandContext(t.Context(), "git", "-c", "user.name=Producer", "-c", "user.email=producer@example.test", "commit", "--allow-empty", "-m", "producer commit")
	commit.Dir = producer.CheckoutDirectory()
	if output, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("producer commit: %v\n%s", err, output)
	}
	if err := os.Rename(repo, repo+"-moved"); err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), bin, "-test.run=^TestCommittedRunCheckoutAcrossProcesses$")
	child.Env = append(os.Environ(), repoEnv+"="+repo, shaEnv+"="+sha, workspaceEnv+"="+workspace)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("consumer process: %v\n%s", err, output)
	}
}
