### Changed

- **store:** Write each job result and lifecycle event once
  Starting and finishing a job writes its result row once instead of twice, and
  lifecycle events are inserted with their state sequence instead of being
  updated after the insert. Recorded results and events are unchanged.
