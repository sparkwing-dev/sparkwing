### Fixed

- **cli:** `sparkwing runs logs --follow` warns on stderr when it cannot read the queue
  It prints one line for each outage. A failure that cannot name the failed step
  also prints the reason on stderr.
