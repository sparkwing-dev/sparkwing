## Every job runs; no earlier result is reused

Sparkwing does not reuse a job's earlier result. A job that declares reuse runs
like any other job.

### Pipeline code

`sparkwing pipeline upgrade` does not rewrite the removed calls, so edit them by
hand. Declare a job without a reuse key:

```go
sparkwing.Job(plan, "build", build)
```

`JobGroup.Memo` is removed: delete the call. `Memo` on a job takes a
`func(context.Context) (sparkwing.MemoValue, error)` and no options, and the
function is never called. Delete imports of
`github.com/sparkwing-dev/sparkwing/sparkwing/inputs` and uses of `MemoTTL`,
`NoMemo`, `RunContext.NoMemo` and `Ref.ProvenRun`.

A host that implements `Services` from `sparkwing/runtime` drops the
`fromProvenRun` argument of `Latest`.

### TypeScript

Delete the `files`, `repoFiles`, `tree`, `env`, `parts`, `constant`, `compose`,
`ignore` and `noMemo` imports, reads of `RunContext.noMemo`, the options argument
of `memo`, and `memo` on a job group.

Before:

```ts
plan.job("build", build).memo(files("src/**"), { ttlMs: 60_000 });
```

After:

```ts
plan.job("build", build);
```

### Proven references

Reading a reference made with `FromProvenRunAtCommit` fails, through
`ctx.latest` too. Remove the reference and the check that read it, so the job
always does its work. Do not keep the reference without the option: it would
read the latest default-branch run.

Before:

```go
last := sparkwing.RefToLastRun[Output]("ci", "build", sparkwing.FromProvenRunAtCommit())
if _, ok := last.TryGet(ctx); ok {
    return nil
}
return build(ctx)
```

After:

```go
return build(ctx)
```

## Retries and commands

- `sparkwing runs retry --run ID --failed` is refused and nothing runs. Use
  `sparkwing runs retry --run ID --all-jobs`. An API client sends mode `all`.
- `sparkwing pipeline trigger NAME --profile PROFILE --trusted` is refused. Use
  `--runner NAME` to run on your own runner.
- `sparkwing run NAME --no-memo` warns that it has no effect. Delete it from
  scripts.

A retry of only the failed jobs that is queued or running when this version
opens the store does not go on to run every job. It is marked failed, its
unfinished jobs are cancelled and its error says that the retry is not available
in this version. If a job of it is still claimed, that job is asked to stop,
every other unfinished job is cancelled, and the run ends when the claimed job
reports. Start it again with `sparkwing runs retry --run ID --all-jobs`.

### API surface

A client that reads the API description stops using these:

- `/api/v1/data/memo/copy`
- `/api/v1/data/memo/lookup`
- `components.schemas.internal.controllerwire.DataMemoLookupRequest`
- `components.schemas.internal.controllerwire.DataMemoLookupResult`
- `components.schemas.internal.controllerwire.DataRecordWriteRequest.properties.expires_at`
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
