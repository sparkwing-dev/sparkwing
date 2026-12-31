### Removed

- **sdk (Breaking):** The Go SDK no longer has `NewGitFromTree` or `GithubOwnerRepo`
  A search of this repository, public code and the maintainers' own pipelines
  found no caller. Read `rc.Git` or call the `sparkwing/git` functions instead.
  `sparkwing pipeline upgrade` does not rewrite a call for you. See the
  [migration guide](docs/migrations/_unreleased.md#read-git-facts-from-the-run).
