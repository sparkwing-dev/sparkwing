### Fixed

- **tests:** The `cmd/sparkwing` tests stay out of the real `LaunchAgents` directory
  On macOS they installed controller definitions into the developer's
  `~/Library/LaunchAgents`. Delete the `dev.sparkwing.controller.*.plist` files
  there whose program is a deleted test binary.
