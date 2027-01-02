## Upgrade the store in place to schema baseline 60

Starting the new controller adds `code_name` and `code_name_unknown` to the runs table, and one index to a SQLite store, in one transaction. A SQLite store is first copied beside itself; back up a PostgreSQL store yourself. Runs already accepted or finished report `code_name_unknown`; queued runs are decided when they are accepted. An older binary refuses the upgraded store, so upgrade clients, runners and controllers together.

## Jobs fail when their host built another program

A run's code is named once, when its plan is sealed. A job's host then compares the program it prepared, by building it or restoring a stored preparation, with the one the run named. When they differ, the job fails before its first step. A separately claimed source expansion or approval `SkipIf` evaluation fails the same way:

    built code changed: this host's program is <build ID> built with go1.26.2 linux/amd64 GOAMD64=v1, the run's program is <build ID> built with go1.26.3 darwin/arm64 GOARM64=v8.0; the Go version, platform or build settings differ

Causes: the source or a dependency changed between the run's planning and the job's preparation (also on one machine, for example a retry after an edit or after a Go upgrade); or the two hosts have another Go version, platform, processor-level setting, build tags or `GOFLAGS`. Give every host that can run jobs of one run the same of each. After an edit or a Go upgrade on one machine, start a new run instead of retrying the old one. Runs whose code has no name (TypeScript, cgo) are not compared.

## Pipeline flags in help and completion come from an earlier run

`sparkwing run <pipeline> --help` and Tab completion no longer build the pipeline. They show the flags sealed in the newest accepted run among the pipeline's five newest runs on the local controller, labelled `as of run #N in <repository>`. Run a pipeline once to see its flags. `pipeline show` still builds the pipeline in the checkout and shows its flags; it takes no `--ref` or `--commit`.

## Prune old pipeline binaries yourself

`cache.max_bytes` and `cache.max_entries` no longer prune anything on their own. Binaries that earlier releases kept under `$SPARKWING_HOME/cache/pipelines` stay on disk. Run `sparkwing cache prune` to trim them to the limits, or `sparkwing cache prune --all-entries` to delete them all.

## Pin local schedules to a commit

A local pin is the checkout's commit. Commit what a pinned schedule must run, then pin it with `sparkwing schedules set --schedule NAME --pin` or `sparkwing schedules install`. A checkout with no readable commit cannot be pinned. A stored pin that records no commit follows the checkout, so pin it again. Check each schedule's lock state with `sparkwing schedules list`.

## Stop reading key and a binary path from cache warm

The JSON from `sparkwing cache warm` has no `key`. For a Go pipeline, `path` is the `.sparkwing` directory, in plain output too. Do not run or copy `path` as a binary.

## Read the commit from the run, not from the build

Go pipelines are built with `-buildvcs=false`, so `debug.ReadBuildInfo` returns no `vcs.*` settings. Read the commit from the run context, `RunContext.Git.SHA`, instead.

## Stop caching compiled pipelines in CI

There is no compiled pipeline cache. Delete any CI step that saves or restores `~/.sparkwing/cache/pipelines`, and remove anything that waits for the `Cache hit: pipeline binary` or `Cache miss: pipeline binary` lines. To keep compiles short, cache Go's module and build caches, for example with `actions/setup-go` and `cache-dependency-path: .sparkwing/go.sum`.

## Drop the removed run flags and cache explain

Delete `--no-bincache` and `--hash-all-files` from every `sparkwing run` command. Delete every use of the cache explain subcommand. None of them has a replacement.

## Stop reading removed API fields

Delete reads of these fields:

- `GET /api/v1/runs/{run}/receipt`: `identity.pipeline_version_hash`. A `receipt_sha` recorded by an earlier release does not match the one this release computes for the same run.
- `GET /api/v1/schedules`: the health field `missing_binary`, and the lock state `missing`.
- `GET /api/v1/pipelines/{name}/sizing`, `GET /api/v1/sizing` and `GET /api/v1/sizing/explain`: `plan_hash`.
- `GET /api/v1/sizing/explain`: the `detail` of the `prev_charge` step.
- A claimed unit's `bootstrap_source`: `no_bincache` and `hash_all_files`.

The API spec loses these:

- `components.schemas.internal.controllerwire.ReceiptIdentity.properties.pipeline_version_hash`
- `components.schemas.internal.controllerwire.HealthView.properties.missing_binary`
- `components.schemas.internal.controllerwire.PipelineProfile.properties.plan_hash`
- `components.schemas.internal.controllerwire.SizingMeasurements.properties.plan_hash`
- `components.schemas.internal.controllerwire.JobSizing.properties.plan_hash`
- `components.schemas.internal.controllerwire.BootstrapSource.properties.no_bincache`
- `components.schemas.internal.controllerwire.BootstrapSource.properties.hash_all_files`
