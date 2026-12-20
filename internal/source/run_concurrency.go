package source

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/pipelines"
)

// RunGroup applies the pipeline's declared limit to a named branch.
func RunGroup(policy *pipelines.Cancellation, repository runspec.RepoKey, branch string) *runspec.RunConcurrency {
	if branch == "" || policy == nil || policy.MaxActiveRuns == nil {
		return nil
	}
	return &runspec.RunConcurrency{Repository: repository, Ref: branch, MaxActiveRuns: *policy.MaxActiveRuns, Eviction: policy.Eviction}
}

// AttachedBranch returns the checked-out branch, or an empty string for detached HEAD.
func AttachedBranch(ctx context.Context, directory string, environment []string) (string, error) {
	client := gitClient{env: gitEnvironment(environment)}
	ref, err := client.run(ctx, directory, "", "symbolic-ref", "--quiet", "HEAD")
	if gitExit(err, 1) {
		return "", nil
	}
	return strings.TrimPrefix(ref, "refs/heads/"), err
}

// LocalOrigin captures the address used to check a submitter's expectation and select its run group.
func LocalOrigin(ctx context.Context, directory string, environment []string) (string, error) {
	client := gitClient{env: gitEnvironment(environment)}
	remote, err := client.run(ctx, directory, "", "remote", "get-url", "origin")
	if gitExit(err, 2) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// safety: Git recognizes an SSH remote only if the colon precedes the first slash.
	first, _, _ := strings.Cut(filepath.ToSlash(remote), "/")
	if remote != "" && !filepath.IsAbs(remote) && !strings.Contains(first, ":") {
		root, err := client.run(ctx, directory, "", "rev-parse", "--show-toplevel")
		if err != nil {
			return "", err
		}
		// safety: Git follows symlinks before "..", while filepath.Join would eliminate ".." first.
		return filepath.EvalSymlinks(root + string(filepath.Separator) + remote)
	}
	return remote, nil
}

// LocalGroupRepository identifies a captured origin, or the checkout itself when it has no origin.
func LocalGroupRepository(ctx context.Context, directory, remote string, environment []string, hosted func(context.Context, string) (runspec.Repository, error)) (runspec.RepoKey, error) {
	switch {
	case strings.HasPrefix(remote, "file://"):
		u, err := url.Parse(remote)
		if err != nil || (u.Host != "" && u.Host != "localhost") || !filepath.IsAbs(u.Path) {
			return "", errors.New("invalid filesystem repository origin")
		}
		directory = u.Path
	case remote == "":
	case filepath.IsAbs(remote):
		directory = remote
	default:
		repo, err := hosted(ctx, remote)
		return repo.Key, err
	}
	client := gitClient{env: gitEnvironment(environment)}
	common, err := client.run(ctx, directory, "", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	repo, err := runspec.CanonicalRepository(runspec.RepoInput{AbsolutePath: common})
	return repo.Key, err
}
