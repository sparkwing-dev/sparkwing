### Fixed

- **controller:** `daemon status` no longer shows old activity counts as current
  When the controller could not read its active work, status went on showing the
  last counts. It now leaves `activity` out of JSON and prints
  `activity: unknown`. The desktop updater already refuses to restart a
  controller whose counts are missing.
