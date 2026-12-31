### Fixed

- **controller:** A local controller with a large database chooses indexes from statistics about its data
  SQLite was choosing indexes without statistics about the data, and on a
  2 GB database it read whole tables for lookups an index covers. Requests
  queued behind those reads and status checks timed out. The controller now
  keeps the statistics current. The first refresh after upgrading starts with
  the controller and takes about 25 seconds on a 2 GB database, one table at
  a time.
