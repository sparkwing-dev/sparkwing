### Fixed

- **controller:** A failed read of active work no longer stops the local controller
  One failed read ended a running controller. It now logs the failure at most
  once a minute, keeps the last known counts and retries every second. It never
  exits as idle while active work is unknown. Startup still fails if this read
  fails.
