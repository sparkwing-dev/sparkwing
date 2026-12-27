### Fixed

- **cache:** Partial runs no longer save memoized passes or dependency caches.
  This covers every job in a `--dry-run` run, and each job whose steps
  `--start-at` or `--stop-at` skipped. A later full run could reuse such a pass
  without running the job, or restore an incomplete directory. Memoized passes
  saved this way before this release stay until they expire; rerun once with
  `--no-memo`. Dependency caches saved this way stay until the lockfile changes.
