### Added

- **cli:** Add `sparkwing daemon start`
  It starts the local controller, dashboard and runner for the home the
  environment resolves, through the same startup that runs use, and prints that
  home and whether `SPARKWING_HOME` or the default selected it. It does nothing
  when a controller already answers and supports `-o json` like
  `daemon status`. Read-only commands that find no controller now name it, and
  `daemon install` on Linux and macOS.
