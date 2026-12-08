## Upgrade the store in place to schema baseline 56

Stop older controllers that share the database and take a backup. Start one
upgraded controller. It reads the capabilities and evaluation units once to
index runner registrations and claimed evaluation leases. Start the other
upgraded controllers after the first is ready.

Allow space for the indexes and, on SQLite, the automatic pre-upgrade backup
beside the database. PostgreSQL blocks writes to both tables until the upgrade
commits. Rehearse the upgrade on a restored copy if the controller has a
startup deadline.

To roll back, stop the upgraded controllers and restore the pre-upgrade backup.
Restoring it discards writes made after the backup.
