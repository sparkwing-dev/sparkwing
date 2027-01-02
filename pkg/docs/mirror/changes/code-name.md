### Added

- **runs:** Run status, run lists and receipts report a code name, or the reason the run has none
  `code_name` is present when the run's code was named; otherwise `code_name_unknown` gives the reason. A run that has not been planned yet shows neither. Two runs with equal names executed the same pipeline code, SDK, engine and build settings. A receipt's hash does not cover these two fields.
- **runs:** TypeScript pipelines and pipelines built with `CGO_ENABLED=1` report `code_name_unknown`
- **runs:** A retry of a planned run reports that run's code name, or its reason for having none
- **api:** Run detail carries `argument_declarations`, the pipeline flags sealed with the run, without the defaults of secret flags

### Changed

- **store (Breaking):** The runs-store schema baseline advances to version 60
  Runs gain two columns for their code name. A starting controller upgrades an existing store in place, and an older binary refuses the upgraded store. See [the migration note](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-60).
- **runs (Breaking):** A job of a named run fails before it starts when its host's program is not the program the run named
  This happens when the source, a dependency, the Go version, the platform or a build setting differs between the host that planned the run and the host that runs the job, and when the job's host cannot measure its program. When both programs were measured, the message gives both build IDs and both hosts' Go version, platform and settings. A separately claimed source expansion or approval `SkipIf` evaluation fails the same way before the generator or predicate starts. The run's owner makes the same check when it resumes a run and when it prepares the source a second time. The owner's refusal is not recorded on the run. If the run then fails because the owner's lease lapsed, it reads `owner execution lost`. See [the migration note](docs/migrations/_unreleased.md#jobs-fail-when-their-host-built-another-program).
- **cli (Breaking):** `sparkwing run <pipeline> --help` and Tab completion show a pipeline's flags as of an earlier accepted run, and no longer build the pipeline
  The label names the run and its repository. They show no flags when the local controller is not running or when none of the pipeline's newest five runs was accepted. They also show none when the controller cannot be read; help then exits non-zero. Help does not follow the selected source. See [the migration note](docs/migrations/_unreleased.md#pipeline-flags-in-help-and-completion-come-from-an-earlier-run).
- **cli (Breaking):** `pipeline list` and pipeline-name completion read only the project file
  `pipeline list` no longer lists flags, and its JSON `args` are empty. Short text comes from the project file's `description`.
- **cli:** `repos show`, `repos list --pipelines` and `repos update` take pipeline names from the project file and leave out hidden pipelines
  They do not build the program to list names. `repos update` does not plan a hidden pipeline before or after a bump. `repos show` also lists the pipeline names found in recorded runs.
- **cli (Breaking):** `cache.max_bytes` and `cache.max_entries` limit only `sparkwing cache prune`
  Nothing prunes automatically. `sparkwing cache status` still reports usage against both limits. See [the migration note](docs/migrations/_unreleased.md#prune-old-pipeline-binaries-yourself).
- **schedules (Breaking):** A local schedule pin records a commit, not a compiled binary or a TypeScript fingerprint
  Each fire of a pinned schedule prepares that commit, so uncommitted edits are not in the pin. `schedules set --pin` refuses a checkout with no readable commit. `schedules install` leaves a new schedule there unpinned, and refuses when a pin already exists. A stored pin that records no commit follows the checkout. A changed TypeScript entry no longer refuses a fire. `schedules show` drops its `binary` and `digest` lines, `schedules list --timer` drops the missing-pin count, and the dashboard drops the binary and the `missing` badge. The API's `lock.binary` and `lock.digest` are empty for a new pin. See [the migration note](docs/migrations/_unreleased.md#pin-local-schedules-to-a-commit).
- **cli (Breaking):** `sparkwing cache warm` no longer reports `key`, and `path` for a Go pipeline is its `.sparkwing` directory
  Before, `path` named the cached binary. See [the migration note](docs/migrations/_unreleased.md#stop-reading-key-and-a-binary-path-from-cache-warm).
- **runs (Breaking):** Go pipelines are built with `-buildvcs=false`
  `debug.ReadBuildInfo` in a pipeline returns no `vcs.*` settings. See [the migration note](docs/migrations/_unreleased.md#read-the-commit-from-the-run-not-from-the-build).
- **runs:** TypeScript preparation runs npm every time it is not restored from a stored preparation
  It runs `npm ci --dry-run` and `npm install` even when `node_modules` is unchanged.
- **observability:** Install timing reports `compile`, never `hit`, for a Go pipeline built on the host
  `hit` still marks a restored preparation.
- **runner:** A restarted local controller starts a new local runner instead of reusing a running one
  The old runner takes no new jobs and finishes the jobs it holds.

### Removed

- **cli (Breaking):** The compiled pipeline binary cache is removed
  A Go pipeline is compiled at each preparation unless a stored preparation is restored. `Cache hit: pipeline binary` and `Cache miss: pipeline binary compiled in ...` are no longer printed. See [the migration note](docs/migrations/_unreleased.md#stop-caching-compiled-pipelines-in-ci).
- **cli (Breaking):** The `--no-bincache` and `--hash-all-files` flags of `sparkwing run` are removed
  Both are refused as removed flags. No flag builds a pipeline with debug symbols. See [the migration note](docs/migrations/_unreleased.md#drop-the-removed-run-flags-and-cache-explain).
- **cli (Breaking):** The cache explain subcommand and its JSON report are removed
  The command is refused as removed. See [the migration note](docs/migrations/_unreleased.md#drop-the-removed-run-flags-and-cache-explain).
- **api (Breaking):** Receipts, schedule health, pipeline sizing and claimed units lose fields
  Removed: the receipt's `identity.pipeline_version_hash`, which changes `receipt_sha`; schedule health's `missing_binary` and the lock state `missing`; `plan_hash` in pipeline profile and sizing responses; the `detail` text of the `prev_charge` step in a sizing explanation; and `no_bincache` and `hash_all_files` in a claimed unit's `bootstrap_source`. See [the migration note](docs/migrations/_unreleased.md#stop-reading-removed-api-fields).
