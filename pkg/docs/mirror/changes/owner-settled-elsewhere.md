### Fixed

- **runs:** An owner no longer exits, leaving its run running, when a cancellation settles a job first
  When a run's cancellation settled a job after the owner read its snapshot, the owner's own write for
  that job was refused and the owner exited, so the run stayed running with its cancellation requested.
  The owner now reads the run again and keeps scheduling.
