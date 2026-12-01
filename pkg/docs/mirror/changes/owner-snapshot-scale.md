### Changed

- **store:** The owner's permission to run its jobs is computed once for each
  group of jobs that share their placement inputs rather than once per job,
  and not at all for finished jobs. For a run of 812 jobs whose settings are
  set in pipeline code, the owner snapshot read takes about half the time it
  did on SQLite and about a tenth on PostgreSQL, where the old query grew with
  the square of the job count.
