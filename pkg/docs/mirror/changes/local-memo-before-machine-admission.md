### Fixed

- **cache:** Let verified memo hits on local controllers skip a busy machine's queue
  A CLI host or built-in runner on the private controller socket can check
  a direct, unmetered job's memo if it would wait, it has no `SkipIf`, and
  the process has no other early check in progress. A miss checks the key
  again under the lease. The local run view shows the running attempt's
  wait, and elapsed time includes it. Losing an already-started host
  during this wait counts as a disruption. Hosted controllers, burst
  admission, and saturated-runner claim selection follow their usual rules.
