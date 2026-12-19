package main

import (
	"context"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
)

func (s *localSourceSelection) runConcurrency(ctx context.Context, flags runFlags, captured []string) (*runspec.RunConcurrency, error) {
	policy := s.project.CancellationFor(s.identity.Name)
	if flags.ref == "HEAD" || flags.commit != "" || flags.index != "" || flags.allowUnadmitted {
		return nil, nil
	}
	group, err := s.checkoutReader.runConcurrency(ctx, &s.git, s.selectedRef, policy, nil)
	if err != nil || group == nil {
		return nil, err
	}
	if !s.source.CommittedCheckout {
		sha, ref, err := s.checkoutReader.resolveRevision(ctx, "HEAD")
		if err != nil {
			return nil, err
		}
		if ref != s.selectedRef || s.git.SHA != "" && sha != s.git.SHA {
			s.git.Ref = ""
			return nil, nil
		}
		status, err := s.checkoutReader.read(ctx, "status", "--porcelain=v1", "--untracked-files=normal")
		if err != nil || status != "" {
			return nil, err
		}
	}
	group.Repository, err = s.checkoutReader.localConcurrencyRepository(ctx, flags.profile, captured)
	return group, err
}

func (c triggerCheckout) runConcurrency(ctx context.Context, git *runspec.Git, ref string, policy *pipelines.Cancellation, snapshot *worktreeSnapshot) (*runspec.RunConcurrency, error) {
	if policy == nil || policy.MaxActiveRuns == nil || git.Ref == "" || ref == "" {
		return nil, nil
	}
	branch, local := strings.CutPrefix(ref, "refs/heads/")
	switch {
	case local:
		if git.Ref != branch && git.Ref != ref {
			return nil, nil
		}
	case strings.HasPrefix(ref, "refs/remotes/origin/"):
		mappings, err := c.read(ctx, "config", "--get-all", "remote.origin.fetch")
		if gitExitCode(err, 1) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		branch = trackedSourceBranch(ref, strings.Split(mappings, "\n"))
		if branch == "" {
			return nil, nil
		}
	default:
		return nil, nil
	}
	if snapshot != nil && git.SHA == snapshot.SHA {
		tree, err := c.read(ctx, "rev-parse", "--verify", "--end-of-options", ref+"^{tree}")
		if err != nil || tree != snapshot.tree {
			return nil, err
		}
	}
	if requested, ok := runspec.OriginTrackingBranch(git.Ref); !local && (!ok || requested != branch) {
		// A custom fetch mapping or origin/HEAD can use a different local name for the selected branch.
		git.Ref = "refs/heads/" + branch
	}
	return source.RunGroup(policy, git.Repository.Key, branch), nil
}

func (c triggerCheckout) localConcurrencyRepository(ctx context.Context, profile string, captured []string) (runspec.RepoKey, error) {
	return source.LocalGroupRepository(ctx, c.directory, c.environment, func(ctx context.Context, remote string) (runspec.Repository, error) {
		return triggerRepository(ctx, remote, func(ctx context.Context, url string) (int64, error) {
			return lookupTriggerGitHubID(ctx, url, profile, captured)
		})
	})
}
