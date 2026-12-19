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

// LocalGroupRepository identifies the origin shared by this checkout and other clients.
func LocalGroupRepository(ctx context.Context, directory string, environment []string, hosted func(context.Context, string) (runspec.Repository, error)) (runspec.RepoKey, error) {
	client := gitClient{env: gitEnvironment(environment)}
	remote, err := client.run(ctx, directory, "", "remote", "get-url", "origin")
	if err != nil && !gitExit(err, 2) {
		return "", err
	}
	// Git treats a colon before the first slash as an SSH remote. A colon
	// later in a relative or absolute filesystem path is a filename character.
	first, _, _ := strings.Cut(filepath.ToSlash(remote), "/")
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
	case !strings.Contains(first, ":"):
		directory = filepath.Join(directory, remote)
	default:
		repo, err := hosted(ctx, remote)
		return repo.Key, err
	}
	common, err := client.run(ctx, directory, "", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	repo, err := runspec.CanonicalRepository(runspec.RepoInput{AbsolutePath: common})
	return repo.Key, err
}
