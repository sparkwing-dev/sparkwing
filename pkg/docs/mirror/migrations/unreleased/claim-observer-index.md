## Upgrade the store in place to schema baseline 45

Schema 45 adds a partial index for recent runner observations. Sparkwing
upgrades a recognized schema 44 store in place without changing run records
or capability rows. Keep a pre-upgrade backup with its matching binary.
An older binary refuses a schema 45 store.

For PostgreSQL, schedule the upgrade in a maintenance window. The index build
blocks writes to capabilities until the upgrade transaction commits.
