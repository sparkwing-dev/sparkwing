## Upgrade the store in place to schema baseline 53

The upgrade runs in one transaction on the recognized previous baseline. It adds the partial index
`idx_capabilities_subject_root`, which finds a subject's root capabilities without reading the team's job awards. No
rows change. Earlier recognized baselines run their existing upgrades first, and SQLite keeps its usual pre-upgrade
backup.

Before upgrading, take a consistent backup with the controller binary that currently opens the store, as
[Upgrade order and rollback](../backup-restore.md#upgrade-order-and-rollback) describes. The older binary refuses a
store at a newer schema, so restore that backup to a separate target to roll back.

For PostgreSQL, the index build reads `capabilities` once and blocks writes to it until the upgrade transaction
commits. The controller applies the upgrade when it opens the store, before it serves.
