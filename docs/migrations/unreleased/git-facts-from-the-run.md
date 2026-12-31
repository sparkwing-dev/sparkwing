## Read Git facts from the run

The Go SDK no longer has `NewGitFromTree` or `GithubOwnerRepo`. A search of
this repository, public code and the maintainers' own pipelines found no caller, so
`sparkwing pipeline upgrade` does not rewrite them. If your pipeline calls one, it
stops compiling when you move its SDK pin; make this change by hand.

Before, inside a job:

```go
g, err := sparkwing.NewGitFromTree(ctx, sparkwing.WorkDir())
if err != nil {
    return err
}
owner, name := sparkwing.GithubOwnerRepo(g.Repo)
```

After, with `rc` from `Plan` captured by the job:

```go
g := rc.Git
owner, name, _ := strings.Cut(g.Repo, "/")
```

- For another checkout, call the functions you need in the `sparkwing/git` package,
  such as `CurrentSHA`, `CurrentBranch`, `DefaultBranch` and `RemoteOriginURL`.
  For a `*Git`, pass their results and the `owner/name` slug to `sparkwing.NewGit`.
- `GithubOwnerRepo` returned two empty strings unless both parts were present.
  `strings.Cut` returns whatever it finds, so check both parts if the slug may be
  malformed.
- The v0.68.0 guide used to offer `NewGitFromTree` as a replacement for
  `CurrentRuntime().Git` inside a job. Use `rc.Git` instead.
