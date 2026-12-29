## Read `sizing` instead of `profiles` from `GET /api/v1/sizing`

Upgrade the CLI and the controller together. Scripts that call the route directly
change as follows:

- Rows are in `sizing`, at most 50 a page and 200 with `limit`. Pass
  `next_cursor` back as `cursor` until `truncated` is false.
- Measurements moved from the row into its `rollup`, which is `null` when the
  pipeline has none. Durations are nanoseconds: `p50_duration_ns` replaces
  `p50_duration_ms`.
- `display`, `node_count`, `cpu_measured` and `generated_at_ms` are removed. Each
  row lists its measured `jobs`.
- In `/api/v1/sizing/explain`, `sizing` replaces `profile`, `sizing.jobs` replaces
  `nodes`, and sample durations are `duration_ns`.
- A controller that keeps no sizing answers 422 `capability_unsupported` instead
  of 501.

The published contract also drops fields that `GET /api/v1/sizing` never served
under these types:

- `components.schemas.internal.controllerwire.SizingDetail` loses `repo`,
  `source` and `memo_excluded`. Read the source from `charge.source`.
- `components.schemas.internal.controllerwire.SizingMeasurements` and
  `components.schemas.internal.controllerwire.JobSizing` lose `cpu_measured`. A
  `null` rollup or a missing job means unmeasured.
