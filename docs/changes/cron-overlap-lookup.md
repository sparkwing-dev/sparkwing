### Fixed

- **schedules:** A failed lookup of the previous run no longer starts a second one
  A schedule that skips a run while the last one is going started it anyway when
  Sparkwing could not look up the last one. The run now waits, and each tick
  reports the failure, until the lookup works or the next run is due.
