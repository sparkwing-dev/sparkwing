### Fixed

- **schedules:** A schedule no longer starts while the minimum cron interval cannot be read
  When the controller could not read the operator's minimum cron interval, it
  started the run anyway, even one the limit forbids. The run now waits and each
  tick reports the failure. When the limit can be read again, the run starts if it
  is still inside its catch-up window; otherwise it is recorded as missed.
