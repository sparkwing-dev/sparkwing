### Fixed

- **runner:** Release a run's runner slot while all local jobs wait for cores
  A run with queued jobs could occupy a runner slot without executing a job.
  Releasing that slot lets another run start. A private local owner can resume
  as soon as a job receives its machine grant.
