### Changed

- **controller:** Let local snapshot and node lookup requests read during SQLite writes
  File-backed WAL stores use one read-only connection for these requests, which see the last committed state.
