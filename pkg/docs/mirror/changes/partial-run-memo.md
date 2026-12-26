### Fixed

- **cache:** Stop a `--dry-run`, `--start-at` or `--stop-at` run from saving a
  memoized pass for a job whose steps it skipped. A later full run served that
  entry and reported success without running the job. Entries such a run saved
  before this release stay until they expire; rerun once with `--no-memo`.
