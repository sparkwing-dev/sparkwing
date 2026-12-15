### Fixed

- **admission:** Finish a burst of runs in arrival order under `auto`
  Under `auto` and `custom` policies, waiters of equal priority and class
  score were served in the order each job became ready, so every queued run's
  later jobs waited behind every other run's jobs and all runs in a burst
  finished near the end. Ties now go to the job of the earlier run. Aging still
  bounds the wait: a queued job is passed by fewer than `aging_every` later
  jobs of an earlier run. `classic` ordering is unchanged.
