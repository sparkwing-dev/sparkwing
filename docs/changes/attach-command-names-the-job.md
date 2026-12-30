### Fixed

- **dashboard:** The attach command shown for a paused job works
  It named the job with `--node`, which `sparkwing debug attach` refuses. It
  uses `--job`.
