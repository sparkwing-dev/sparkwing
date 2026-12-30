### Fixed

- **controller:** The local controller exits with an error when its socket fails
  It stopped with status 0, so systemd and launchd did not restart it. An
  intended stop still exits 0.
- **cli:** Waiting for a local controller that answers with errors says why
  The probe failure is logged once and included in the final error.
