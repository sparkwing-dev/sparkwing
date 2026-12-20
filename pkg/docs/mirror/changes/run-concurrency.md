### Added

- **runs:** Limit active standalone runs per pipeline and branch
  Set `max_active_runs` and `eviction: fifo` under `defaults.cancellation` or
  a pipeline's `cancellation` block. A CI client can pass the commit and branch
  with `--ref SHA --for-branch BRANCH`. Admitting a new run at capacity cancels
  the oldest participating run. See [active run limits](docs/authoring-pipelines.md#limit-active-runs-per-pipeline-and-ref).

### Changed

- **store (Breaking):** The runs-store schema advances from version 58 to 59
  SQLite and PostgreSQL stores upgrade in place. Existing runs remain independent.
  Older controllers cannot open the upgraded store. See the
  [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-59).
