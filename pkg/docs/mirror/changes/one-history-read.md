### Changed

- **controller (Breaking):** Local job history has one route
  `GET /api/v1/runs/{run}/local-host/job-history` replaces `job-durations`, and
  `may-start` no longer returns `expected_p99_ms` and `sample_count`. See [the migration guide](docs/migrations/_unreleased.md#read-job-history-from-job-history).

### Fixed

- **admission:** A short measured job can pass a blocked job when the CPU burst lane is off
  Custom mode with `interactive_burst.cores: 0` treated every local job's
  duration as unknown, so none could pass within `backfill_delay`.
