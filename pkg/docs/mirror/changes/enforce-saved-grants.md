### Fixed

- **daemon:** Check that a job is still granted before lowering its priority
  Under an `enforce` budget on Linux, the controller could nice a job whose
  grant failed to save, a job superseded by a `cancel_others` semaphore claim,
  or a process that had reused an ended job's PID, and jobs granted during
  startup were niced before the budget's cgroup existed. The controller now
  writes the cgroup limits after startup reconciliation commits. When the
  worker for a saved grant runs, it checks that the ticket is still granted on
  the same lease and that the root process still has the start time recorded
  at admission. A release, or a PID reused, between those checks and the
  priority and cgroup changes can still be affected.
