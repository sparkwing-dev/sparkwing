### Changed

- **admission:** Bound how long a lower priority waits under `auto`
  `Plan.Priority` and `--priority` were strict, so a lower-priority job could
  wait indefinitely while higher-priority work kept arriving. Under `auto`, a
  waiting job joins the front of the queue once 64 newer requests have
  arrived. Overdue jobs compete in job arrival order, even after
  `queue priority --set front` or `--set back`. In `custom` mode,
  `priority_aging_after` sets the bound. Set it to zero to keep priority
  strict. The `classic` order is unchanged.
