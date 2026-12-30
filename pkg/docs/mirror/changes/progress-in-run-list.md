### Fixed

- **controller + dashboard:** The run list no longer reads every running run to show progress
  It fetched the full detail of each running run on every refresh, and a slow
  controller received new reads before the last ones finished. `GET /api/v1/runs`
  now reports `jobs_done` and `jobs_total` for running runs.
