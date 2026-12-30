### Added

- **runs:** Run events say why a job lost its runner and when it was last heard
  `job_requeued` had an empty payload. It now names its `cause`: `lease_lapse`
  when the runner stopped renewing, or `release` when the runner handed the job
  back. When a lease lapses, that event or the job's final one also carries
  `last_heard_at`. A runner that died after a minute no longer looks like hours
  of work.
