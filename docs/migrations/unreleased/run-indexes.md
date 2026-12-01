## Upgrade the store in place to schema baseline 46

Schema 46 changes three indexes on `runs` in one transaction on the recognized
schema 45 baseline:

- It adds the partial index `idx_runs_live` on `runs(team, id)` for pending
  and running runs.
- It adds `idx_runs_list_filter` on `runs(team, number, status, git_sha,
  parent_run_id, started_at, finished_at)`. Every column is bounded, so a run
  with a long pipeline, branch or repository name upgrades and is admitted as
  before.
- It drops `idx_runs_live_children`, which `idx_runs_live` replaces.

No rows change. Earlier recognized baselines run their existing upgrades
first, and SQLite keeps its usual pre-upgrade backup. Keep that backup with its
matching binary; an older binary refuses a schema 46 store.

For PostgreSQL, schedule the upgrade in a maintenance window. Each index build
blocks writes to `runs`, and the drop blocks all access to `runs`, until the
upgrade transaction commits. The two index builds and the drop hold these locks
only briefly, for a time that grows with the size of `runs`. The controller
applies the upgrade when it opens the store, before it serves.

No CLI, SDK or pipeline configuration change is required.
