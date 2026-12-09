## Upgrade the store in place to schema baseline 57

Stop controllers sharing the database and take a backup. Start one upgraded
controller. It scans the capability table to build two retention indexes and
rebuilds two blob record indexes to include the repository key. Start the
remaining upgraded controllers once the first is ready.

Allow space for building the indexes and, on SQLite, the automatic
pre-upgrade backup beside the database. PostgreSQL blocks writes to the
capability table and reads and writes to the blob records table until the
upgrade commits.

To roll back, stop the upgraded controllers and restore the pre-upgrade
backup. Restoring it discards writes made after the backup.
