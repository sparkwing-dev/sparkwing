### Fixed

- **local execution:** An owner checks shared concurrency slots before trying to
  claim a ready job. If another worker wins the slot, the job releases its
  worker capacity and keeps the owner's snapshot wait open until state changes
  or its next eligibility check.
