## Upgrade the store in place to schema baseline 47

Schema 47 adds a compact policy projection for job claims and scheduling.
The controller upgrades the store on open and fills the projection from
decodable seals on unfinished runs. It preserves existing run and job records.
Older binaries refuse the upgraded store.

For SQLite, allow time and space for the automatic pre-upgrade backup. Keep
the backup with its matching binary. For PostgreSQL, schedule a maintenance
window because the upgrade locks the runs table until it commits.

Before upgrading, take a consistent backup with the controller binary that
currently opens the store, as [Upgrade order and
rollback](../backup-restore.md#upgrade-order-and-rollback) describes. To
recover, stop the upgraded controller before restoring. Restore the backup to
a separate target, such as a new SQLite file or an empty PostgreSQL database,
and open that target with the older binary. The older binary refuses a store
at a newer schema, so it cannot open the upgraded store.
