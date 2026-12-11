### Changed

- **Local admission:** The auto CPU burst lane accepts requests from any
  workload class with at least three duration samples, a measured p99 of at most
  30 seconds, and a charge of at most one core.
