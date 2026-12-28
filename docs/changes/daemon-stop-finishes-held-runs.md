### Fixed

- **controller + runner:** `sparkwing daemon stop` finishes runs that are in
  progress when a job has yet to start. The stop used to wait forever for such
  a run, because the stopping controller refused its remaining jobs, and only
  `--force` ended it. The local runner now finishes every job of the runs it
  already holds, then the controller exits. This applies only while the
  controller is stopping: a runner that retires itself, for example because
  its version is no longer allowed, still starts no more jobs. New runs still
  wait for the next controller. A job waiting on a child run that no runner
  has claimed still needs `--force`. A run waiting for an approval, or paused
  for debugging, keeps the stop waiting.
