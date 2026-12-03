package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
)

func TestReacquireKeepsAcceptedPipelineExecutable(t *testing.T) {
	t.Run("explicit pipeline commit", func(t *testing.T) {
		checkReacquiredPipelineExecutable(t, true)
	})
	t.Run("implicit pipeline commit", func(t *testing.T) {
		checkReacquiredPipelineExecutable(t, false)
	})
}

func checkReacquiredPipelineExecutable(t *testing.T, explicitPipelineCommit bool) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("SPARKWING_HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	repo := initSnapshotRepo(t)
	dir := filepath.Join(repo, ".sparkwing")
	program := func(value string) string {
		return fmt.Sprintf("package main\nimport (\"fmt\"; _ \"github.com/sparkwing-dev/sparkwing/sparkwing\")\nfunc main(){fmt.Print(%q)}\n", value)
	}
	writeSDKFixture(t, dir, program("sealed"))
	runSnapshotGit(t, repo, "add", ".")
	runSnapshotGit(t, repo, "commit", "-qm", "pipeline")
	sha := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "HEAD"))
	spec := source.Spec{RepoKey: "local:" + repo, LocalCheckout: repo, CommittedCheckout: true, SHA: sha}
	if explicitPipelineCommit {
		spec.PipelineSHA = sha
	}
	opts, err := hostSourceOptions(home, os.Environ(), secrets.NewMasker(), true)
	if err != nil {
		t.Fatal(err)
	}
	opts.Run = "run-accepted-pipeline"
	entry, err := source.Acquire(t.Context(), spec, opts)
	if err != nil {
		t.Fatal(err)
	}
	run := func(entry *source.Entry) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), entry.Command[0], entry.Command[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	if got := run(entry); got != "sealed" {
		t.Fatalf("first command=%q", got)
	}
	spec.Engine = &entry.Engine.Identity
	writeSnapshotFile(t, entry.CheckoutDirectory(), ".sparkwing/main.go", program("workspace"), 0o600)
	writeSnapshotFile(t, entry.CheckoutDirectory(), "job-output", "preserved", 0o600)
	if err := entry.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := source.Acquire(t.Context(), spec, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if got, err := os.ReadFile(filepath.Join(next.CheckoutDirectory(), "job-output")); err != nil || string(got) != "preserved" {
		t.Fatalf("job output %q, %v", got, err)
	}
	if next.SHA != sha || next.Engine.Identity != *spec.Engine {
		t.Fatalf("reacquired source changed identity: SHA=%s engine=%+v", next.SHA, next.Engine.Identity)
	}
	if got := run(next); got != "sealed" {
		t.Fatalf("successor command printed %q, want sealed", got)
	}
}
