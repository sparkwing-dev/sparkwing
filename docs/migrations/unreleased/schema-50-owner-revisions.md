## Upgrade the store in place to schema baseline 50

Schema 50 adds revision tracking for SQLite owner snapshots. The controller
upgrades schema 49 on open and preserves existing run and job records. Earlier
recognized baselines go through their intermediate upgrades. Older binaries
refuse the upgraded store.

For SQLite, allow time and disk space for the automatic pre-upgrade backup
and index builds. Other writers wait until the migration commits. SQLite
frees revision pages when a run finishes, and later owner reads use full
snapshots. Freed pages can be reused by the store.

PostgreSQL continues to serve full owner snapshots. Upgrading a PostgreSQL
store from schema 49 records the new baseline without adding revision objects.
