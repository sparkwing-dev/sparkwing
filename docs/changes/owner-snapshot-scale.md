### Changed

- **store:** The owner's permission to run its jobs is computed once per
  distinct job shape rather than once per job, and not at all for finished
  jobs. A run of 812 waiting or dispatching jobs reads its owner snapshot in
  about a tenth of the time it took before on SQLite, and about a fiftieth on
  PostgreSQL, where the old query grew with the square of the job count.
