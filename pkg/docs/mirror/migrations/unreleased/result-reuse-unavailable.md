## Every job runs; no earlier result is reused

Sparkwing no longer reuses a job's earlier result. Every job in a run executes.

### Pipeline code

A pipeline built with an earlier SDK still plans: a job that declares `Memo`
runs, and reading a proven reference fails. When you move the SDK pin,
`sparkwing pipeline upgrade` does not rewrite the removed calls, so edit them by
hand.

Before:

```go
sparkwing.Job(plan, "build", build).Memo(inputs.Compose(inputs.Const("v1"), inputs.RepoFiles()), sparkwing.MemoTTL(time.Hour))
```

After:

```go
sparkwing.Job(plan, "build", build)
```

`JobGroup.Memo` is removed: declare `Memo` on each job. `Memo` takes a
`func(context.Context) (sparkwing.MemoValue, error)` and no
options. The function is never called. Delete imports of
`github.com/sparkwing-dev/sparkwing/sparkwing/inputs`, uses of `NoMemo` and
`RunContext.NoMemo`, and in TypeScript the `files`, `repoFiles`, `tree`, `env`,
`parts`, `constant`, `compose`, `ignore` and `noMemo` exports.

Reading a reference made with `FromProvenRunAtCommit` fails, through
`ctx.latest` too. Remove the option and the check that depended on it, so the job
always does its work.

A host that implements `Services` from `sparkwing/runtime` drops the last
argument of `Latest`.

Before:

```go
Latest(ctx context.Context, pipeline, job string, maxAge time.Duration, fromAnyRun, fromProvenRun bool) (json.RawMessage, error)
```

After:

```go
Latest(ctx context.Context, pipeline, job string, maxAge time.Duration, fromAnyRun bool) (json.RawMessage, error)
```

### Commands

- `sparkwing runs retry --run ID --failed` is refused and nothing runs. Use
  `sparkwing runs retry --run ID --all-jobs`.
- `sparkwing pipeline trigger NAME --profile PROFILE --trusted` is refused. Use `--runner NAME` to run
  on your own runner.
- `sparkwing run NAME --no-memo` warns that it has no effect. Delete it from
  scripts.

### Runs recorded before the upgrade

The store schema is unchanged and stored plans still decode. A job in a queued
run that declares reuse runs. A retry of only the failed jobs that is queued or
running when the new controller opens the store is marked failed, its unfinished
jobs are cancelled and its error says that the retry is not available in this
version. Start it again with `sparkwing runs retry --run ID --all-jobs`.

### API surface

A client that reads the API description stops using these:

- `/api/v1/data/memo/copy`
- `/api/v1/data/memo/lookup`
- `POST /api/v1/data/memo/copy`
- `POST /api/v1/data/memo/lookup`
- `components.schemas.internal.controllerwire.DataMemoLookupRequest`
- `components.schemas.internal.controllerwire.DataMemoLookupResult`
- `components.schemas.internal.controllerwire.LatestRun.properties.proven_at_commit`
- `components.schemas.internal.controllerwire.MaterializedResultSource`
- `components.schemas.internal.controllerwire.ReconcileRequest.properties.materialize_only`
- `components.schemas.internal.controllerwire.ReconcileRequest.properties.policy`
- `components.schemas.internal.controllerwire.ReconcileRequest.properties.source`
- `components.schemas.internal.controllerwire.ReconcileResponse.properties.source`
- `components.schemas.internal.controllerwire.RetryDetail`
- `components.schemas.internal.controllerwire.ReuseSource`
- `components.schemas.internal.controllerwire.RunDetail.properties.retry`
- `components.schemas.internal.runspec.Display.properties.proof_eligible`
- `components.schemas.internal.runstate.MaterializedResultSource`
- `components.schemas.internal.runstate.RetrySelection`
- `components.schemas.internal.runstate.RunRow.properties.Retry`
- `components.schemas.sparkwing.protocol.MemoInput`
- `components.schemas.sparkwing.protocol.MemoSpec`
