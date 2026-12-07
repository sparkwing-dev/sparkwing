### Fixed

- **Cloud billing:** Late heartbeats record the billing hold stop before refusing renewal
  A heartbeat after the drain shortens the lease to the drain so settlement
  charges through that deadline.
