### Fixed

- **Cloud billing:** Late heartbeats record the billing hold stop before refusing renewal
  When the controller first sees a job heartbeat after the drain, it expires
  the lease and bills the job through the moment it refuses renewal.
