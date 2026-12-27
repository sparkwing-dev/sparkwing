### Fixed

- **admission:** Skip local jobs on a full machine without waiting for CPU
  On a full machine, the host now evaluates `SkipIf` before the job queues for
  its machine reservation, so a job that skips finishes without one. A job that
  does not skip then queues as before and does not evaluate `SkipIf` again. Jobs
  with both `SkipIf` and `Memo` now check the memo early too. A process runs up
  to four early checks at a time, and other jobs still evaluate `SkipIf` after
  admission. Early predicates run outside the CPU reservation. Metered and burst
  jobs are unchanged. A predicate's answer can now be older than the job's
  body: a job that does not skip may wait for the machine after its predicate
  ran. Such a job's attempt has started while it waits, so a host that dies
  during the wait uses one of the job's disruptions.
