### Fixed

- **daemon:** Lower job priority only for saved, still-granted jobs
  Under an `enforce` budget on Linux, the controller could nice a job whose
  grant failed to save, a job superseded by a `cancel_others` semaphore claim,
  or a process that had reused an ended job's PID, and jobs granted during
  startup were niced before the budget's cgroup existed. The controller now
  sets up the cgroup once startup succeeds, then nices a job only while its
  ticket is still granted and its root process still has the start time
  recorded at admission. A PID reused in the moment between that check and the
  change can still be affected.
