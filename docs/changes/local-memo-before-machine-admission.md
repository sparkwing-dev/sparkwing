### Fixed

- **cache:** Let verified memo hits on local controllers skip a busy machine's queue
  A CLI host or built-in runner on the private controller socket can check
  a direct, unmetered job's memo before reservation only when the machine
  is too full to grant the job immediately and the job has no `SkipIf`.
  On the built-in runner, unreserved work can include checkout, engine
  resolution, SDK installation, and building the pipeline. Each
  execution process allows one early check at a time, including that
  preparation. A miss checks the key again under the lease. The local run view shows the running attempt's
  wait, and elapsed time includes it. Losing an already-started host
  during this wait counts as a disruption. Hosted controllers, burst
  admission, and saturated-runner claim selection follow their usual rules.
