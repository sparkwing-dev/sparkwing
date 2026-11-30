### Fixed

- macOS local runner jobs inherit a higher open-file limit from the runner's
  launch agent. Test suites that open hundreds of files and sockets can run
  without exhausting the default launchd limit.
