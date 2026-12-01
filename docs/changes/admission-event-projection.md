### Fixed

- **controller:** Write run admission events outside the admission lock, after
  the admission state commits. The controller logs event drops if the projection
  buffer fills or shutdown interrupts a write.
