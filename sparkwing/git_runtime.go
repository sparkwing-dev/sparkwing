package sparkwing

import (
	"context"
	"strings"

	"github.com/sparkwing-dev/sparkwing/sparkwing/git"
)

// Git is the run-scoped view of a single git working tree, supplied
// through RunContext.Git.
//
// Data fields (SHA, Branch, Repo, RepoURL) are populated by the
// orchestrator at run start. Methods (IsDirty, FilesetHash, …) shell
// out fresh each call against `workDir`, which is left unexported so
// callers can't spoof "I'm running in repo X" without going through
// NewGit.
type Git struct {
	SHA           string `json:"sha,omitempty"`            // full 40-char commit
	Branch        string `json:"branch,omitempty"`         // "main", "" when detached
	DefaultBranch string `json:"default_branch,omitempty"` // origin/HEAD target; "" when no remote
	Repo          string `json:"repo,omitempty"`           // "owner/name"
	RepoURL       string `json:"repo_url,omitempty"`       // "git@github.com:owner/name.git"

	workDir string `json:"-"`
}

// NewGit constructs a Git with the supplied data fields and workDir.
// Used by the orchestrator at dispatch time.
func NewGit(workDir, sha, branch, defaultBranch, repo, repoURL string) *Git {
	return &Git{
		SHA:           sha,
		Branch:        branch,
		DefaultBranch: defaultBranch,
		Repo:          repo,
		RepoURL:       repoURL,
		workDir:       workDir,
	}
}

// WorkDir returns the absolute path of the working tree this Git
// describes, or "" when constructed without a real clone.
func (g *Git) WorkDir() string {
	if g == nil {
		return ""
	}
	return g.workDir
}

// ShortSHA returns g.SHA truncated to 12 chars; safe to call on a
// nil receiver (returns "").
func (g *Git) ShortSHA() string {
	if g == nil || g.SHA == "" {
		return ""
	}
	if len(g.SHA) > 12 {
		return g.SHA[:12]
	}
	return g.SHA
}

// Name returns the bare repo name (the part after the last "/" in
// Repo). Empty when Repo is unset. Use Repo for the unambiguous
// "owner/name" slug.
func (g *Git) Name() string {
	if g == nil || g.Repo == "" {
		return ""
	}
	if i := strings.LastIndex(g.Repo, "/"); i >= 0 {
		return g.Repo[i+1:]
	}
	return g.Repo
}

// IsDirty reports whether the working tree has uncommitted changes.
// Errors when not in a git repo (no env fallback).
func (g *Git) IsDirty(ctx context.Context) (bool, error) {
	return git.IsDirty(ctx, g.dir())
}

// FilesetHash returns a deterministic hash of the build context: tracked
// files and untracked files Git does not ignore, less .dockerignore matches.
func (g *Git) FilesetHash(ctx context.Context) (string, error) {
	return git.FilesetHash(ctx, g.dir())
}

// ChangedFiles returns repo-relative paths modified between `since`
// and HEAD. `since` is any git revision; empty falls back to the
// working tree's currently-modified set.
func (g *Git) ChangedFiles(ctx context.Context, since string) ([]string, error) {
	return git.ChangedFiles(ctx, g.dir(), since)
}

// TagsAtHead returns every tag pointing at HEAD.
func (g *Git) TagsAtHead(ctx context.Context) ([]string, error) {
	return git.TagsAtHead(ctx, g.dir())
}

// LatestTag returns the highest semver tag with prefix.
func (g *Git) LatestTag(ctx context.Context, prefix string) (string, error) {
	return git.LatestTag(ctx, g.dir(), prefix)
}

// PushTag creates the annotated tag locally and pushes it to origin.
// Refuses to overwrite an existing tag (ErrTagAlreadyExists).
func (g *Git) PushTag(ctx context.Context, tag, message string) error {
	return git.PushTag(ctx, g.dir(), tag, message)
}

func (g *Git) dir() string {
	if g == nil {
		return ""
	}
	return g.workDir
}
