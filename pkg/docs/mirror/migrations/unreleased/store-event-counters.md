## Upgrade the store in place to schema baseline 51

The controller copies each run's event sequence and retained byte count to
the new counter table when it opens the store. It preserves event history
and does not rewrite the run document. Older binaries refuse the upgraded store.

SQLite makes its usual pre-upgrade backup. Allow disk space for that backup
and the new table. Stop the controller before replacing it. For PostgreSQL,
allow a maintenance window while the upgrade creates the table and copies
the counters.
