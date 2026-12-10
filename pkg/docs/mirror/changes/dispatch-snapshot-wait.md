### Fixed

- **local execution:** A ready job that misses its claim keeps the owner's
  snapshot subscription open. The job releases its worker slot and retries
  when its state changes or the eligibility check is due.
