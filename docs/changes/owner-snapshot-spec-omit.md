### Changed

- **controller:** An owner names the sealed spec it already holds on each run
  snapshot read, and the controller then leaves that spec out of its answer
  instead of sending it again, about 820 bytes for each of the run's jobs.
  Engines and controllers from before this change keep sending and receiving
  the spec in full.
