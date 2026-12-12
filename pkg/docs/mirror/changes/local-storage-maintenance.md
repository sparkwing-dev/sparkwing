### Fixed

- **controller:** Keep local lease reaping active during storage maintenance
  The hourly pass runs alongside the reaper and joins on controller shutdown.
  If run effect reconciliation times out during a storage pass, the local
  controller logs a warning and retries on the next tick.
