## Read the error envelope from failed log and event stream reads

A script needs this change if it reads the error body or status of one of the
last three routes, or calls one of the first four without
`Accept: application/json`. The CLI and the dashboard need no change.

- `GET /api/v1/runs/{run}/logs`
- `GET /api/v1/runs/{run}/logs/search`
- `GET /api/v1/runs/{run}/jobs/{job}/logs`
- `GET /api/v1/runs/grep`
- `GET /api/v1/runs/{run}/jobs/{job}/logs/stream`
- `GET /api/v1/runs/{run}/jobs/{job}/logs/completeness`
- `GET /api/v1/runs/{run}/events/stream`

Before:

```json
{"error":"q is required"}
```

After:

```json
{"error":{"code":"bad_request","message":"q is required"}}
```

Read the text from `error.message` and branch on `error.code`.

These statuses change:

| Failure | Before | After |
| --- | --- | --- |
| `logs/stream` or `logs/completeness` cannot read the log | 502 | 500 `internal` |
| any of these reads finds the store busy or the controller stopping | 500 or 502 | 503 `unavailable` with `Retry-After` |
| `logs/stream` names a job the run does not have | 501, empty body | 404 `not_found` |
| the run is deleted during a job log read, `logs/stream` or `logs/completeness` | 500 or 502 | 404 `not_found` |

Retry a 503. Do not retry the 404.
