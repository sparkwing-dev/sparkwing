### Fixed

- **controller:** Start even if the terminal admission lookup times out
  The controller logs the lookup failure and retries during its periodic
  admission sweep.
