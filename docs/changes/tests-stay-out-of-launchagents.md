### Fixed

- **tests:** The `cmd/sparkwing` tests no longer install controller definitions into the
  developer's `~/Library/LaunchAgents` on macOS. Delete the
  `dev.sparkwing.controller.*.plist` files there whose program is a deleted test binary.
