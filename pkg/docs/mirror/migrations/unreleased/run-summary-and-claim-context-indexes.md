## Upgrade the store in place to schema baseline 48

When the controller opens a recognized schema 47 store, it installs claim
context and run-list indexes in one transaction. The upgrade changes no run
records. SQLite takes its usual pre-upgrade backup. Keep that backup with its
matching binary because an older binary refuses a schema 48 store.

Five new indexes are built, including three on jobs. Two existing run indexes
are rebuilt for sorted pagination. On PostgreSQL each build blocks writes to
its table until commit, and dropping the old indexes also blocks reads of the
runs table. Schedule an in-place PostgreSQL upgrade in a maintenance window.
The hosted controller recreates its store, so its index setup occurs during
startup. PostgreSQL build time on a million-job store has not been measured.
