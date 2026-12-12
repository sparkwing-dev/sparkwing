### Fixed

- **controller:** Keep local lease reaping active during storage maintenance
  The hourly pass runs alongside the reaper and joins on controller shutdown.
