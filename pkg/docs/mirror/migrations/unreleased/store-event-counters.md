## Upgrade the store in place to schema baseline 51

The controller copies each run's event sequence and retained byte count to
the new counter table when it opens the store. It preserves event history
and does not rewrite the run document. Older binaries refuse the upgraded store.

SQLite makes its usual pre-upgrade backup. Allow disk space for that backup
and the new table. Stop the controller before replacing it. For PostgreSQL,
allow a maintenance window while the upgrade creates the table and copies
the counters.

Before upgrading, take a consistent backup with the controller binary that
currently opens the store, as [Upgrade order and
rollback](../backup-restore.md#upgrade-order-and-rollback) describes. To
recover, stop the upgraded controller before restoring. Restore the backup to
a separate target, such as a new SQLite file or an empty PostgreSQL database,
and open that target with the older binary. The older binary refuses a store
at a newer schema, so it cannot open the upgraded store.
