## Read job history from `job-history`

This affects only a program that calls the local controller's private
`/local-host/` routes itself. Sparkwing's own commands need no change.

The route `/api/v1/runs/{run}/local-host/job-durations` is now
`/api/v1/runs/{run}/local-host/job-history`. It returns `jobs`, an object
per job, in place of the `durations_ms` map. In `api/openapi.yaml` its schema is
`components.schemas.internal.localhostwire.LocalJobHistory` in place of
`components.schemas.internal.localhostwire.LocalJobDurations`.

Before:

```json
{"durations_ms": {"build": 4200}}
```

After:

```json
{"jobs": {"build": {"mean_ms": 4200, "p99_ms": 9100, "samples": 12}}}
```

`mean_ms` is absent when no counted attempt succeeded. `jobs` covers every job
of the recent runs, not only the jobs of this run.

`POST /api/v1/runs/{run}/local-host/may-start` no longer returns
`expected_p99_ms` and `sample_count`, which are fields of
`components.schemas.internal.runstate.AcquireSlotResponse`. Read `p99_ms` and
`samples` from `job-history` with the same credential.
