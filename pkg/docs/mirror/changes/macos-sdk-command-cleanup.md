### Fixed

- **SDK:** Handle commands that exit during session capture or cleanup on macOS.
  A verified exit no longer fails the job. Cleanup still reports errors when it cannot confirm that the session ended.
