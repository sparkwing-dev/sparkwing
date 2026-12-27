### Fixed

- **controller:** A `state.db` that lost its schema is refused instead of silently replaced
  Startup used to create a new store over an empty `state.db`, or over one whose
  `state.db-wal` file was lost before SQLite's first checkpoint. Earlier runs and
  secrets disappeared without a warning. In a home that has held a store, startup
  now refuses that file and gives the steps to restore a backup or start fresh.
  `sparkwing doctor` still advises starting the controller in that home, and the
  start then prints the refusal. After a reset, a start that fails before it
  creates the store can leave a file that the next start refuses; move it aside
  again. A PostgreSQL controller still creates a new store in an emptied database
  without a warning.
- **controller:** Startup warns when it creates a store in a home that has held one
  Moving `state.db` aside still starts a fresh store. The warning tells an
  operator who did not move the file how to restore a backup.
- **controller:** A failed OIDC audit privacy check reports its cause
  Database corruption, lock timeouts, disk errors and lost connections used to
  tell the operator to investigate audit payloads. Only an audit payload that the
  database cannot parse still gives that advice, because the database's own error
  can quote the payload.
