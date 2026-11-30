### Fixed

- **controller:** Limit repeated queue-event writes under load
  Live admission state tracks each update. Run history samples changed queue
  details and retains the initial wait and final grant.
