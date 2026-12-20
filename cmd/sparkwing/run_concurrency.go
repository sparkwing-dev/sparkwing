package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
)

func (c triggerCheckout) branchRunRef(ctx context.Context, ref, sha, branch string) (string, error) {
	if branch == "" {
		return "", nil
	}
	if !runspec.IsCommitID(ref) || !strings.EqualFold(ref, sha) {
		return "", errors.New("--for-branch requires a full commit ID in --ref")
	}
	name := "refs/heads/" + strings.TrimPrefix(branch, "refs/heads/")
	if _, err := c.read(ctx, "check-ref-format", name); err != nil {
		return "", fmt.Errorf("invalid --for-branch: %w", err)
	}
	return name, nil
}

func (s localSourceSelection) runConcurrency(ctx context.Context, flags runFlags, captured []string) (*runspec.RunConcurrency, error) {
	group := source.RunGroup(s.project.CancellationFor(s.identity.Name), s.git.Repository.Key, strings.TrimPrefix(flags.forBranch, "refs/heads/"))
	if group == nil {
		return nil, nil
	}
	repository, err := s.checkoutReader.localConcurrencyRepository(ctx, flags.profile, captured)
	if err != nil {
		return nil, err
	}
	group.Repository = repository
	return group, nil
}

func (c triggerCheckout) localConcurrencyRepository(ctx context.Context, profile string, captured []string) (runspec.RepoKey, error) {
	return source.LocalGroupRepository(ctx, c.directory, c.environment, func(ctx context.Context, remote string) (runspec.Repository, error) {
		return triggerRepository(ctx, remote, func(ctx context.Context, url string) (int64, error) {
			return lookupTriggerGitHubID(ctx, url, profile, captured)
		})
	})
}
