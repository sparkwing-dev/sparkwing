## Upgrade the store in place to schema baseline 48

When the controller opens a recognized schema 47 store, it installs claim
context and run-list indexes in one transaction. The upgrade changes no run
records. SQLite takes its usual pre-upgrade backup. Keep that backup with its
matching binary because an older binary refuses a schema 48 store.

Five new indexes are built, including three on jobs. Two existing run indexes
are rebuilt for sorted pagination. On PostgreSQL each build blocks writes to
its table until commit, and dropping the old indexes also blocks reads of the
runs table. Schedule an in-place PostgreSQL upgrade in a maintenance window.
A hosted controller on PostgreSQL upgrades the same way, in place; its
operator coordinates the locks and owns recovery. PostgreSQL build time on a
million-job store has not been measured.

Before upgrading, take a consistent backup with the controller binary that
currently opens the store, as [Upgrade order and
rollback](../backup-restore.md#upgrade-order-and-rollback) describes. To
recover, stop the upgraded controller before restoring. Restore the backup to
a separate target, such as a new SQLite file or an empty PostgreSQL database,
and open that target with the older binary. The older binary refuses a store
at a newer schema, so it cannot open the upgraded store.
