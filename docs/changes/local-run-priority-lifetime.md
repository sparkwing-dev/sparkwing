### Fixed

- **queue:** Keep priority changes for known local runs between jobs and across
  controller restarts. Completed and canceled runs give up their overrides.
