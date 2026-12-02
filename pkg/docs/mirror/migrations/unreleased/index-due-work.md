## Upgrade the store in place to schema baseline 49

Schema 49 adds partial indexes for due leases and claim attention. SQLite also
indexes queued job deadlines and initializes queue counts from existing jobs.
The controller upgrades recognized baselines before serving and preserves
existing runs and jobs. Keep the SQLite pre-upgrade backup with its matching
binary. Older binaries refuse an upgraded store.

Schedule a PostgreSQL upgrade in a maintenance window. The index builds take
share locks that block writes to runs, nodes, triggers, and evaluation units
until the upgrade transaction commits.
