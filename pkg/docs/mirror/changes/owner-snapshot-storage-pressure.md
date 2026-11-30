### Fixed

- **controller:** Retry held owner snapshots during temporary SQLite storage
  exhaustion. A retry checks the owner's current lease before returning run
  state.
