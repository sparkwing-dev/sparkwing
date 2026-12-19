## Upgrade the store in place to schema baseline 59

Stop all controllers sharing the database and take a backup. Start one
upgraded controller to add the active run group index to the SQLite or
PostgreSQL store. Existing runs continue independently. Start the remaining
controllers when the upgrade completes. Allow space beside the SQLite database
for its automatic pre-upgrade backup.

To roll back, stop the upgraded controllers and restore the pre-upgrade backup.
Restoring it discards writes made after that backup.
