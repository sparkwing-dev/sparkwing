### Changed

- **cli + controller:** Large run listings no longer load each run's jobs, spec and plan
  `sparkwing runs list` requests `GET /api/v1/runs?view=summary` for ordinary listings and pipeline totals.
  Summaries include status, timestamps, repository, revision, agent and retry information. The response carries
  `"view":"summary"`. Requests without the parameter keep their existing response. The CLI uses full details
  for `--error`, `--search` and `--group-by`, and accepts full details from older controllers.
  Combining `view=summary` with an API `error` or `search` filter returns HTTP 400.

- **store (Breaking):** Run lists read a compact copy of the inputs fixed at admission
  The schema baseline advances to version 55. SQLite and PostgreSQL upgrade existing runs at startup. See the [schema 55 upgrade guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-55).
