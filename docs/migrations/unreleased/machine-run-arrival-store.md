## Upgrade the store in place to schema baseline 58

Stop controllers sharing the database and take a backup. Start one upgraded
controller. It creates the machine run arrival table and its indexes. Start
the remaining upgraded controllers when the first is ready. Allow space for
the automatic pre-upgrade backup beside a SQLite database.

On its first start, the machine controller assigns each active run the order
of its earliest surviving capacity request. A run with no surviving request
establishes its position the next time it requests capacity.

To roll back, stop the upgraded controllers and restore the pre-upgrade
backup. Restoring it discards writes made after the backup.
