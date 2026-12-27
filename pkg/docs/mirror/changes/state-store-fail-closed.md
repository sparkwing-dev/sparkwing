### Fixed

- **controller:** An emptied `state.db` in a home that has held a store is refused instead of silently replaced
  Startup used to create a new store over a zero-byte file, so earlier runs and
  secrets disappeared without a warning. The refusal gives the restore and
  start-fresh steps. `sparkwing doctor` still advises starting the controller in
  that home, and the start then prints the refusal. Moving `state.db` aside still
  starts a fresh store. After such a reset, a start that fails before the store is
  created leaves an empty file that the next start refuses; move it aside again.
  Startup does not detect a store whose data was still in `state.db-wal` when that
  file was lost, which can happen after a controller is killed before SQLite's
  first checkpoint.
- **controller:** A corrupt audit table stops startup with SQLite's corruption error instead of an OIDC privacy error
  `sparkwing daemon start` on a corrupt store prints only SQLite's error, without
  restore steps.
