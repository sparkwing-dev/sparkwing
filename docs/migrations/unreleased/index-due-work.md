## Upgrade the store in place to schema baseline 49

Schema 49 adds partial indexes for due leases and claim attention. SQLite also
indexes queued job deadlines and initializes queue counts from existing jobs.
The controller upgrades recognized baselines before serving and preserves
existing runs and jobs. Keep the SQLite pre-upgrade backup with its matching
binary. Older binaries refuse an upgraded store.

Schedule a PostgreSQL upgrade in a maintenance window. The index builds take
share locks that block writes to runs, nodes, triggers, and evaluation units
until the upgrade transaction commits.

Before upgrading, take a consistent backup with the controller binary that
currently opens the store, as [Upgrade order and
rollback](../backup-restore.md#upgrade-order-and-rollback) describes. To
recover, stop the upgraded controller before restoring. Restore the backup to
a separate target, such as a new SQLite file or an empty PostgreSQL database,
and open that target with the older binary. The older binary refuses a store
at a newer schema, so it cannot open the upgraded store.
