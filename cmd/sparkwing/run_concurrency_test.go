package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/source"
)

func TestLocalAndHostedRunConcurrency(t *testing.T) {
	repo, _ := triggerPreparationRepo(t)
	runSnapshotGit(t, repo, "remote", "set-url", "origin", "ssh://git@ci.example.com/team/repo.git")
	const config = `defaults:
  cancellation: {max_active_runs: 2, eviction: fifo}
pipelines:
  - {name: ci, entrypoint: Deploy}
  - {name: owned, entrypoint: Deploy, cancellation: {}}
`
	writeSnapshotFile(t, repo, ".sparkwing/sparkwing.yaml", config, 0o600)
	writeSnapshotFile(t, repo, "input", "published", 0o600)
	runSnapshotGit(t, repo, "add", ".")
	runSnapshotGit(t, repo, "commit", "-qm", "publish pipeline")
	sha := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "HEAD"))
	runSnapshotGit(t, repo, "checkout", "-qb", "local-only")
	writeSnapshotFile(t, repo, "input", "unpublished", 0o600)
	runSnapshotGit(t, repo, "commit", "-qam", "other checkout")
	writeSnapshotFile(t, repo, "input", "working tree", 0o600)
	for _, tc := range []struct {
		pipeline, ref, branch string
		grouped               bool
	}{
		{"ci", sha, "topic", true},
		{"ci", sha, "refs/heads/topic", true},
		{"ci", sha, "", false},
		{"ci", "", "", false},
		{"ci", "local-only", "", false},
		{"owned", sha, "topic", false},
	} {
		t.Run(tc.pipeline+"/"+tc.ref+"/"+tc.branch, func(t *testing.T) {
			flags := runFlags{ref: tc.ref, forBranch: tc.branch}
			home := t.TempDir()
			local, err := selectLocalRunSource(t.Context(), home, filepath.Join(repo, ".sparkwing"), tc.pipeline, flags, os.Environ(), secrets.NewMasker())
			if err != nil {
				t.Fatal(err)
			}
			defer local.execution.Close()
			localGroup, err := local.runConcurrency(t.Context(), flags, os.Environ())
			if err != nil {
				t.Fatal(err)
			}
			if tc.branch != "" {
				flags.expectOrigin = "ssh://git@ci.example.com/team/repo.git"
				matching, err := local.runConcurrency(t.Context(), flags, os.Environ())
				if err != nil || (matching == nil) != (localGroup == nil) {
					t.Fatalf("matching origin: group=%v, error=%v", matching, err)
				}
				flags.expectOrigin = "ssh://git@ci.example.com/team/other.git"
				if _, err := local.runConcurrency(t.Context(), flags, os.Environ()); err == nil || !strings.Contains(err.Error(), "--expect-origin") {
					t.Fatalf("mismatched origin for %s: %v", tc.pipeline, err)
				}
			}
			input := triggerPreparationInput(repo)
			input.pipeline, input.ref, input.forBranch = tc.pipeline, tc.ref, tc.branch
			hosted, err := prepareTriggerSource(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			for _, group := range []*runspec.RunConcurrency{localGroup, hosted.concurrency} {
				if !tc.grouped {
					if group != nil {
						t.Fatalf("independent run has group %+v", group)
					}
					continue
				}
				want := runspec.RunConcurrency{Repository: "git:ci.example.com/team/repo", Ref: "topic", MaxActiveRuns: 2, Eviction: "fifo"}
				if group == nil || *group != want {
					t.Fatalf("group = %+v, want %+v", group, want)
				}
			}
			if tc.branch != "" {
				for _, git := range []runspec.Git{local.git, hosted.git} {
					if git.SHA != sha || git.Ref != "refs/heads/topic" {
						t.Fatalf("branch run selected %+v", git)
					}
				}
				checkout, err := local.checkout(t.Context(), home, os.Environ())
				if err != nil {
					t.Fatal(err)
				}
				defer checkout.Close()
				bytes, err := os.ReadFile(filepath.Join(checkout.CheckoutDirectory(), "input"))
				if err != nil || string(bytes) != "published" {
					t.Fatalf("branch run read %q: %v", bytes, err)
				}
			}
		})
	}
}

func TestBranchRunRequiresExactCommitAndValidBranch(t *testing.T) {
	repo, sha := triggerPreparationRepo(t)
	local, _ := parseRunFlagsArgs([]string{"--ref", sha, "--for-branch", "topic"})
	hosted, err := parseTriggerFlagsArgs([]string{"ci", "--profile", "ci", "--ref", sha, "--for-branch", "topic"})
	if local.parseErr != nil || err != nil || local.forBranch != "topic" || hosted.forBranch != "topic" {
		t.Fatalf("branch arguments: local=%q (%v), hosted=%q (%v)", local.forBranch, local.parseErr, hosted.forBranch, err)
	}
	local, _ = parseRunFlagsArgs([]string{"--for-branch", "topic"})
	if local.parseErr == nil {
		t.Fatal("branch run accepted an implicit working tree")
	}
	for _, args := range [][]string{
		{"--expect-origin", "/upstream"},
		{"--ref", sha, "--for-branch=", "--expect-origin", "/upstream"},
		{"--ref", sha, "--for-branch", "topic", "--expect-origin="},
		{"--ref", sha, "--for-branch", "topic", "--expect-origin", "https://user:password@example.org/repo"},
	} {
		parsed, _ := parseRunFlagsArgs(args)
		if parsed.parseErr == nil {
			t.Fatal("accepted an invalid origin assertion")
		}
	}
	if _, err := parseTriggerFlagsArgs([]string{"ci", "--ref", sha, "--for-branch", "topic", "--working-tree"}); err == nil {
		t.Fatal("branch run accepted an uploaded working tree")
	}
	runSnapshotGit(t, repo, "tag", "-a", "annotated", "-m", "label", sha)
	tag := strings.TrimSpace(runSnapshotGit(t, repo, "rev-parse", "refs/tags/annotated"))
	flags := runFlags{ref: tag, forBranch: "topic"}
	if _, err := selectLocalRunSource(t.Context(), t.TempDir(), filepath.Join(repo, ".sparkwing"), "deploy-prod", flags, os.Environ(), secrets.NewMasker()); err == nil {
		t.Fatal("local branch run accepted the object ID of an annotated tag")
	}
	input := triggerPreparationInput(repo)
	input.ref, input.forBranch = tag, "topic"
	if _, err := prepareTriggerSource(t.Context(), input); err == nil {
		t.Fatal("hosted branch run accepted the object ID of an annotated tag")
	}
	reader := triggerCheckout{directory: repo, environment: os.Environ()}
	for _, pair := range []struct{ ref, branch string }{
		{"topic", "topic"}, {"HEAD", "topic"}, {"", "topic"}, {sha, "bad..name"}, {sha, "refs/heads/"},
	} {
		if _, err := reader.branchRunRef(t.Context(), pair.ref, sha, pair.branch); err == nil {
			t.Errorf("accepted ref %q for branch %q", pair.ref, pair.branch)
		}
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
	want, err := reader.localConcurrencyRepository(t.Context(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	reader.directory = clone
	for _, origin := range []string{repo, relative, "file://" + repo} {
		runSnapshotGit(t, clone, "remote", "set-url", "origin", origin)
		address, err := source.LocalOrigin(t.Context(), clone, reader.environment)
		if err != nil {
			t.Fatal(err)
		}
		got, err := reader.localConcurrencyRepository(t.Context(), address, "", nil)
		if err != nil || got != want {
			t.Errorf("origin %q: %q, %v; want %q", origin, got, err, want)
		}
	}
}

func TestRelativeOriginUsesThePhysicalWorktree(t *testing.T) {
	repo, _ := triggerPreparationRepo(t)
	parent := t.TempDir()
	checkout := filepath.Join(parent, "checkout")
	runSnapshotGit(t, repo, "clone", "--quiet", repo, checkout)
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(parent, link); err != nil {
		t.Skipf("cannot create directory symlink: %v", err)
	}
	relative, err := filepath.Rel(checkout, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, ".git"), filepath.Join(checkout, "depot")); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{relative, "depot/.."} {
		runSnapshotGit(t, checkout, "remote", "set-url", "origin", address)
		got, err := source.LocalOrigin(t.Context(), filepath.Join(link, "checkout"), os.Environ())
		if err != nil || got != want {
			t.Fatalf("relative origin %q from linked checkout = %q, want %q: %v", address, got, want, err)
		}
	}
}
