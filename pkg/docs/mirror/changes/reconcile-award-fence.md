### Changed

- **controller:** Owner self-claims return faster. In a 10,000-job SQLite run,
  median wall time fell from 626 ms to 74.5 ms. Owners can request the job
  lease and bearer alone. Callers that use the full award still receive the
  accepted spec and plan.
