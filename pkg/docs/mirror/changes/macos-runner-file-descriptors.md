### Fixed

- **runner:** Raise the open-file limit for macOS local runner jobs
  Jobs inherit a soft limit of 4,096 open files and sockets from the local
  runner's launch agent.
