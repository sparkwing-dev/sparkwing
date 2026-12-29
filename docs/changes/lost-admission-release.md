### Fixed

- **runner:** A finished job's cores and memory return soon after the local controller answers again
  Previously, if the controller did not answer within five seconds of a job
  finishing, or one second of a queued job being cancelled, that job's capacity
  or queue place stayed held until its runner process exited or its run ended.
  The runner now logs a warning and keeps retrying the release in the background.
