### Changed

- **controller (Breaking):** Local job history has one route
  `GET /api/v1/runs/{run}/local-host/job-durations` returns `jobs` in place of
  `durations_ms`, and `may-start` no longer returns `expected_p99_ms` and
  `sample_count`. See [the migration guide](docs/migrations/_unreleased.md#read-job-history-from-job-durations).
