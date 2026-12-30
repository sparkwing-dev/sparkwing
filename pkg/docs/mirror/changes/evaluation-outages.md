### Fixed

- **runner:** An outage no longer counts as a failed `SkipIf` check or generator
  An unreachable controller, a failed engine download or a process that did not
  start failed the approval or the generator as if its code had. The work is now
  recovered like any other lost work, up to the disruption cap. Code that fails
  or exits still fails.
