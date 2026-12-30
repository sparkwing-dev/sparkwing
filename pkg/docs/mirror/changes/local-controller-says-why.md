### Fixed

- **controller:** The local controller exits with an error when its socket fails
  It exited with status 0, so systemd and launchd did not restart it.
- **cli:** A command waiting on a local controller that answers with errors says what it answered
  The command logs the controller's answer once and includes the last one in its
  final error.
