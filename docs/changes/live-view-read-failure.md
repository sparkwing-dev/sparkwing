### Fixed

- **cli:** A followed run warns on stderr when it cannot read the queue
  `sparkwing run`, `sparkwing pipeline trigger` and `sparkwing runs logs --follow`
  print one line for each outage. A failure that cannot name the failed step
  also prints the reason on stderr.
