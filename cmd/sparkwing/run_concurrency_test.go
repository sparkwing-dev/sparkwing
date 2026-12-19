package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
)

func TestLocalAndHostedRunConcurrency(t *testing.T) {
	repo, _ := triggerPreparationRepo(t)
	runSnapshotGit(t, repo, "remote", "set-url", "origin", "https://ci.example.com/org/project.git")
	cfg := `defaults:
  cancellation: {max_active_runs: 2, eviction: fifo}
pipelines:
  - {name: ci, entrypoint: Deploy}
  - {name: owned, entrypoint: Deploy, cancellation: {}}
`
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", cfg, 0o600)
	runSnapshotGit(t, repo, "add", ".sparkwing")
	runSnapshotGit(t, repo, "commit", "--quiet", "-m", "enable concurrency")
	runSnapshotGit(t, repo, "checkout", "-qb", "topic")
	runSnapshotGit(t, repo, "tag", "pinned")
	sha := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "HEAD"))
	want := runspec.RunConcurrency{Repository: "git:ci.example.com/org/project", Ref: "topic", MaxActiveRuns: 2, Eviction: "fifo"}
	for _, tc := range []struct {
		name, ref string
		enabled   bool
	}{
		{"ci", "", true},
		{"ci", "topic", true},
		{"ci", "refs/heads/topic", true},
		{"ci", "pinned", false},
		{"ci", sha, false},
		{"owned", "topic", false},
	} {
		t.Run(tc.name+"/"+tc.ref, func(t *testing.T) {
			flags := runFlags{ref: tc.ref}
			local, err := selectLocalRunSource(t.Context(), t.TempDir(), filepath.Join(repo, ".sparkwing"), tc.name, flags, os.Environ(), secrets.NewMasker())
			if err != nil {
				t.Fatal(err)
			}
			defer local.execution.Close()
			input := triggerPreparationInput(repo)
			input.pipeline, input.ref = tc.name, tc.ref
			hosted, err := prepareTriggerSource(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			localGroup, err := local.runConcurrency(t.Context(), flags, os.Environ())
			if err != nil {
				t.Fatal(err)
			}
			for label, group := range map[string]*runspec.RunConcurrency{"local": localGroup, "hosted": hosted.concurrency} {
				if tc.enabled && (group == nil || *group != want) || !tc.enabled && group != nil {
					t.Errorf("%s group = %+v, expected participation %t", label, group, tc.enabled)
				}
			}
		})
	}
	runSnapshotGit(t, repo, "tag", "topic")
	local, err := selectLocalRunSource(t.Context(), t.TempDir(), filepath.Join(repo, ".sparkwing"), "ci", runFlags{}, os.Environ(), secrets.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	defer local.execution.Close()
	group, err := local.runConcurrency(t.Context(), runFlags{}, os.Environ())
	if err != nil || group == nil || *group != want {
		t.Fatalf("branch with same-named tag: local=%+v, err=%v", group, err)
	}
	input := triggerPreparationInput(repo)
	input.pipeline = "ci"
	hosted, err := prepareTriggerSource(t.Context(), input)
	if err != nil || hosted.concurrency == nil || *hosted.concurrency != want {
		t.Fatalf("branch with same-named tag: hosted=%+v, err=%v", hosted.concurrency, err)
	}
	flags := runFlags{ref: "topic", commit: sha}
	pin, err := selectLocalRunSource(t.Context(), t.TempDir(), filepath.Join(repo, ".sparkwing"), "ci", flags, os.Environ(), secrets.NewMasker())
	if err != nil {
		t.Fatal(err)
	}
	defer pin.execution.Close()
	if group, err := pin.runConcurrency(t.Context(), flags, os.Environ()); err != nil || group != nil {
		t.Fatalf("explicit pin grouping: %+v, %v", group, err)
	}
	numericBranch := strings.Repeat("a", 40)
	runSnapshotGit(t, repo, "checkout", "-qb", numericBranch)
	hosted, err = prepareTriggerSource(t.Context(), input)
	if err != nil || hosted.concurrency == nil || hosted.concurrency.Ref != numericBranch {
		t.Fatalf("implicit hex branch: hosted=%+v, err=%v", hosted.concurrency, err)
	}
}

func TestFilesystemOriginsShareRunLimit(t *testing.T) {
	repo, _ := triggerPreparationRepo(t)
	runSnapshotGit(t, repo, "remote", "remove", "origin")
	clone := filepath.Join(t.TempDir(), "clone")
	runSnapshotGit(t, repo, "clone", "--quiet", repo, clone)
	relative, err := filepath.Rel(clone, repo)
	if err != nil {
		t.Fatal(err)
	}
	reader := triggerCheckout{directory: repo, environment: os.Environ()}
	want, err := reader.localConcurrencyRepository(t.Context(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	reader.directory = clone
	for _, origin := range []string{repo, relative, "file://" + repo} {
		runSnapshotGit(t, clone, "remote", "set-url", "origin", origin)
		got, err := reader.localConcurrencyRepository(t.Context(), "", nil)
		if err != nil || got != want {
			t.Errorf("origin %q: %q, %v; want %q", origin, got, err, want)
		}
	}
}

func TestUploadedRunLimitUsesCapturedTree(t *testing.T) {
	repo, _ := triggerPreparationRepo(t)
	runSnapshotGit(t, repo, "remote", "set-url", "origin", "https://ci.example.com/org/project.git")
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", "defaults:\n  cancellation: {max_active_runs: 1, eviction: fifo}\npipelines:\n- {name: ci, entrypoint: Deploy}\n", 0o600)
	runSnapshotGit(t, repo, "add", ".sparkwing")
	runSnapshotGit(t, repo, "commit", "--quiet", "-m", "enable limit")
	for _, dirty := range []bool{false, true} {
		if dirty {
			writeSnapshotFile(t, repo, "pending", "local changes", 0o600)
		}
		snapshot, err := captureWorktreeSnapshot(t.Context(), os.Environ(), repo, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := snapshot.close(); err != nil {
				t.Error(err)
			}
		})
		input := triggerPreparationInput(repo)
		input.pipeline, input.snapshot = "ci", snapshot
		selected, err := prepareTriggerSource(t.Context(), input)
		if err != nil || (selected.concurrency != nil) == dirty {
			t.Fatalf("dirty=%v: group=%+v, err=%v", dirty, selected.concurrency, err)
		}
		for _, flags := range []runFlags{{}, {pipelineRef: "HEAD"}} {
			local, err := selectLocalRunSource(t.Context(), t.TempDir(), filepath.Join(repo, ".sparkwing"), "ci", flags, os.Environ(), secrets.NewMasker())
			if err != nil {
				t.Fatal(err)
			}
			group, err := local.runConcurrency(t.Context(), flags, os.Environ())
			if closeErr := local.execution.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil || (group != nil) == dirty {
				t.Fatalf("local dirty=%v, pipeline-ref=%q: group=%+v, err=%v", dirty, flags.pipelineRef, group, err)
			}
		}
	}
}
