### Fixed

- **cache:** Let verified local memo hits skip a busy machine's queue
  An ordinary unmetered job without `SkipIf` can check its memo if it
  would otherwise have to wait and the process has no other early check
  in progress. This applies to local jobs and jobs already awarded to
  runners that share local admission. A miss checks the key again under
  the lease. The running attempt shows its wait and includes it in elapsed
  time. Losing an already-started host during this wait counts as a
  disruption. Burst admission and saturated-runner claim selection
  follow their usual rules.
