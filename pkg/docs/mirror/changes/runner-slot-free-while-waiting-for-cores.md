### Fixed

- **runner:** Release a local run's runner slot while all its jobs wait for cores
  On the private local runner, a run with queued jobs could occupy a runner
  slot without executing a job. Releasing that slot lets another run start, and
  the run resumes as soon as a job receives its machine grant. Enrolled runners
  keep the slot, because a waiting job can hold a concurrency group permit that
  the next run needs.
