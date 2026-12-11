### Fixed

- **admission:** Report the exact CPU available at each grant and refusal.
  On macOS, measure host load across process exits. Count registered host
  commands in job CPU and reserve uncertain CPU until it can be measured.
  On Linux, account for shared ancestor quotas and processor affinity. Queue
  JSON includes the admission revision and the unresolved share of CPU.
