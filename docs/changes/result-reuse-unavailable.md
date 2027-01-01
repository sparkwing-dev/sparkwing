### Removed

- **sdk (Breaking):** Result reuse is not available: a job that declares it is never skipped because of an earlier result
  A job that declares `Memo` (`memo` in TypeScript) runs, and the run says each
  time the job is claimed that result reuse is not available. Reading a
  `FromProvenRunAtCommit` reference fails with a "not available" error. Removed
  from Go: `JobGroup.Memo`, `MemoInput`, `MemoKeyFn`, `MemoOption`, `MemoTTL`,
  `NoMemo`, `Ref.ProvenRun`, `RunContext.NoMemo` and the `inputs` package
  (`Compose`, `Const`, `Env`, `Files`, `Ignore`, `Parts`, `RepoFiles`,
  `RepoFilesOption`, `Tree`). `JobNode.Memo` now takes only the key function,
  and `Services.Latest` in `sparkwing/runtime` no longer takes `fromProvenRun`.
  Removed from TypeScript: `MemoOptions`, `MemoInput`, `RepoFilesOption`,
  `noMemo`, `RunContext.noMemo`, `ignore`, `files`, `env`, `parts`, `constant`,
  `tree`, `repoFiles`, `compose` and `JobGroup.memo`; `Job.memo` takes only a key
  function and `memoKey` no longer returns `noMemo`. See the
  [migration guide](docs/migrations/_unreleased.md#result-reuse-is-not-available).

- **cli + api (Breaking):** No earlier result is reused, and a retry runs every job
  `sparkwing run --no-memo` is accepted and warns that it has no effect.
  `sparkwing runs retry --failed`, `sparkwing pipeline trigger --trusted` and a
  retry with mode `failed` are refused. The dashboard has no "Rerun from failed"
  action. A saved retry of only the failed jobs that has not finished when you
  upgrade does not go on to run every job. Removed or changed on the wire: the
  two memo cache routes, the `from_proven_run` query parameter, the `retry`
  object of run detail, the `proof_eligible` field of a run's display, the
  `cached` count of run trends, the `job_memoized` and `memo_served` event kinds,
  and the `expires_at` field of a data record write; `memo_ttl` and `no_memo` are
  optional. A run can now end with the reason `retry_unavailable`. See the
  [migration guide](docs/migrations/_unreleased.md#retries-and-commands).
