### Changed

- **admission:** Bound how long a lower priority waits under `auto`
  `Plan.Priority` and `--priority` were strict, so a lower-priority job could
  wait indefinitely while higher-priority work kept arriving. Under `auto`, a
  waiting job joins the front of the queue once 64 newer requests have
  arrived. Overdue jobs compete for available capacity in job arrival order. The `custom` setting `priority_aging_after` sets the bound,
  and `0` keeps priority strict. `classic` ordering is unchanged.
