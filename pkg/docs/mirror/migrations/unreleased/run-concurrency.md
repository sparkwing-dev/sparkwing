## Upgrade the store in place to schema baseline 59

Stop all controllers sharing the database. Back up PostgreSQL before starting
the upgrade. For SQLite, allow space beside the database for its automatic
pre-upgrade backup. Start one upgraded controller to add the active run group
index. Existing runs continue independently. Older controllers cannot open
the upgraded store. Upgrade the remaining controllers before restarting them.

To roll back, stop the upgraded controllers and restore the pre-upgrade backup.
Restoring it discards writes made after that backup.
