### Fixed

- **admission:** Never grant queued work of an ended run when the daemon restarts
  When several runs ended or were deleted by storage retention while the local
  daemon was stopped, releasing one run's lease at startup could briefly grant
  another ended run's queued job and record that grant. The daemon now removes
  the queued requests of all such runs together before it releases anything, so
  the freed capacity goes to live work.
