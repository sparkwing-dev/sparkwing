## Upgrade the store in place to schema baseline 52

The upgrade runs in one transaction on the recognized previous baseline:

- It creates the empty table `run_retirements`, which marks each run retention has chosen to delete until the run
  and its logs are gone, and the empty table `run_pins`, which records runs a person has asked retention to keep.
- It adds partial indexes that deleting a run seeks by: `idx_runs_team_finished` on finished runs,
  `idx_source_uploads_bound_run`, `idx_blob_records_run`, `idx_blob_receipts_run`, `idx_cron_fires_run`,
  `idx_nodes_requirements_ref` and `idx_triggers_requirements_ref`.
- It adds the indexes the keep rules read: `idx_runs_branch_finished` on finished runs by branch, and
  `idx_runs_parent` and `idx_runs_replay_of` on child and replay runs.

No rows change. Earlier recognized baselines run their existing upgrades first, and SQLite keeps its usual
pre-upgrade backup.

Before upgrading, take a consistent backup with the controller binary that currently opens the store, as
[Upgrade order and rollback](../backup-restore.md#upgrade-order-and-rollback) describes. To recover, stop the
upgraded controller before restoring. Restore the backup to a separate target, such as a new SQLite file or an empty
PostgreSQL database, and open that target with the older binary. The older binary refuses a store at a newer schema,
so it cannot open the upgraded store.

For PostgreSQL, schedule the upgrade in a maintenance window. Each index build reads its whole table once and blocks
writes to it until the upgrade transaction commits; `nodes` is usually the largest. The controller applies the
upgrade when it opens the store, before it serves.

### The first retention pass deletes the backlog past the limit

This is a breaking change, and the deletion cannot be undone. If `run_retention_days` is set, including the 90-day
default of a multi-team controller, the first pass after the upgrade deletes every eligible run that finished longer
ago than the limit. Earlier releases deleted almost none of
them: every finished run queued internal effects that nothing delivered, and retention skipped any run with an
undelivered effect. Expect the first passes to work through the whole backlog, a few hundred runs a second at most,
in short steps that leave the controller serving; the controller log reports how many runs each pass marks, the
oldest and newest, and why.

Retention also now deletes a run's log objects with the run. A store whose `run_retention_days` is below its log
retention class, 30 days for local and unfunded teams, used to keep runs with logs until the logs expired.

Retention keeps, whatever its age, the last finished run and the latest successful run of each pipeline and branch,
pinned runs, and runs that live work still needs. Undelivered effects and webhook deliveries no longer hold a run.
Webhook deliveries expire within a day of the finish. A GitHub check or profile update is retried until delivered, so
one still undelivered when its run reaches the age limit is dropped with the run: after an outage longer than the
retention age, the GitHub check stays at its last delivered state. No CLI, SDK or pipeline configuration change is
required.

### A database backup does not bring back deleted logs

Retention deletes a run's log objects from object storage, or a local controller's run directories, as well as the
run's rows. Restoring a database backup brings back the rows but not the logs, so a restored run that retention had
deleted has no logs. To keep the logs recoverable, back up the object storage bucket or the run directories with the
database, as the [backup](../backup-restore.md#backup) section describes.

### Check the retention age before you start the upgraded controller

The first retention pass starts as soon as the upgraded controller starts, and it deletes every eligible run older
than the age the store holds. Which age applies depends on the deployment:

- A single-team controller (deployment kind `local`) keeps every run while `run_retention_days` is unset or zero.
- A multi-team controller (deployment kinds `team` and `cloud`) writes a 90-day `run_retention_days` when it starts
  and finds the setting unset. Zero, or any other value an operator set, stays as set.

Set the age you want while the old controller still runs, with the storage settings that
[Bound storage growth](../self-hosting.md#bound-storage-growth) describes; zero keeps every run. Then stop the
controller and read the value the store holds. On SQLite, against the stopped store:

```bash
sqlite3 /srv/sparkwing/state.db \
  "SELECT CAST(value AS TEXT) FROM settings WHERE key = 'operator.run_retention_days';"
```

On PostgreSQL:

```bash
psql 'service=sparkwing' -X -c \
  "SELECT convert_from(value, 'UTF8') FROM settings WHERE key = 'operator.run_retention_days';"
```

The query prints the age in days. No row means the setting is unset: a single-team controller then keeps every run,
and a multi-team controller writes and applies 90 days when it starts. `GET /api/v1/operator/object-store` reports
an unset age as zero, so read the store itself to tell the two apart.
