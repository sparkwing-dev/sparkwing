### Added

- **cli:** Explain repeated and interrupted job attempts in `runs status`
  Pretty summary and timeline output list each attempt of a job that ran more
  than once or lost its runner, with its recorded outcome and reason. Each
  attempt is followed by what Sparkwing did next: an application retry under the
  job's retry policy, a requeue on a new claim after runner loss, or a stop at
  cancellation, the runner-loss limit or the last application failure. A lost
  runner's attempt says that whether the job's code finished is unknown. Run
  status does not record a job's configured retry limit, so the output names
  retries used rather than retries remaining.
