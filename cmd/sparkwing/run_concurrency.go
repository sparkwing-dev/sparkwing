package main

import (
	"context"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
)

func (s localSourceSelection) runConcurrency(ctx context.Context, flags runFlags, captured []string) (*runspec.RunConcurrency, error) {
	policy := s.project.CancellationFor(s.identity.Name)
	if flags.commit != "" || flags.index != "" || flags.allowUnadmitted {
		return nil, nil
	}
	group, err := s.checkoutReader.runConcurrency(ctx, s.git, flags.ref, policy, nil)
	if err != nil || group == nil {
		return nil, err
	}
	if !s.source.CommittedCheckout {
		status, err := s.checkoutReader.read(ctx, "status", "--porcelain=v1", "--untracked-files=normal")
		if err != nil || status != "" {
			return nil, err
		}
	}
	group.Repository, err = s.checkoutReader.localConcurrencyRepository(ctx, flags.profile, captured)
	return group, err
}

func (c triggerCheckout) runConcurrency(ctx context.Context, git runspec.Git, selector string, policy *pipelines.Cancellation, snapshot *worktreeSnapshot) (*runspec.RunConcurrency, error) {
	if policy == nil || policy.MaxActiveRuns == nil || git.Ref == "" || selector == "HEAD" || runspec.IsCommitID(selector) {
		return nil, nil
	}
	if selector == "" {
		selector = "refs/heads/" + git.Ref
	}
	ref, err := c.read(ctx, "rev-parse", "--verify", "--symbolic-full-name", "--end-of-options", selector)
	if err != nil {
		return nil, err
	}
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || (git.Ref != branch && git.Ref != ref) {
		return nil, nil
	}
	if snapshot != nil && git.SHA == snapshot.SHA {
		tree, err := c.read(ctx, "rev-parse", "--verify", "--end-of-options", ref+"^{tree}")
		if err != nil || tree != snapshot.tree {
			return nil, err
		}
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
