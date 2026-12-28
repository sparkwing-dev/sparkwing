### Fixed

- **cache:** Partial runs no longer save memoized passes or dependency caches
  This covers every job in a `--dry-run`, `--start-at` or `--stop-at` run. A
  later full run could reuse such a pass without running the job, or restore an
  incomplete directory. This release ignores every memoized pass and dependency
  cache saved by earlier versions, because they do not record whether the run was
  partial. Each job runs once and each dependency cache fills once after the
  upgrade. Earlier versions keep using their own entries, so upgrade every
  runner.
