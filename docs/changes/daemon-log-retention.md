### Fixed

- **daemon:** Check the controller log size each minute while serving. Preserve
  the most recent 2 MiB in the previous log when rotating an oversized file.
