### Added

- **runs:** Limit active standalone runs per pipeline and branch
  Set `max_active_runs` and `eviction: fifo` under `defaults.cancellation` or
  a pipeline's `cancellation` block. A CI client can pass the commit and branch
  with `--ref SHA --for-branch BRANCH`. Admitting a new run at capacity cancels
  the oldest participating run. See [active run limits](docs/authoring-pipelines.md#limit-active-runs-per-pipeline-and-ref).
  The schema baseline advances to version 59. See the
  [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-59).
