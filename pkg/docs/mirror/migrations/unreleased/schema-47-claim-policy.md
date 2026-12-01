## Upgrade the store in place to schema baseline 47

Schema 47 adds a compact policy projection for job claims and scheduling.
The controller upgrades the store on open and fills the projection from
decodable seals on unfinished runs. It preserves existing run and job records.
Older binaries refuse the upgraded store.

For SQLite, allow time and space for the automatic pre-upgrade backup. Keep
the backup with its matching binary. For PostgreSQL, schedule a maintenance
window because the upgrade locks the runs table until it commits.
