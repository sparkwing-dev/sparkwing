### Fixed

- **daemon:** Lower job priority only for grants the controller saved
  Under an `enforce` budget on Linux, a grant whose state save failed, or a
  waiter granted and then released during controller startup cleanup, could
  still have its process niced, including a process that had reused an ended
  job's PID. The controller now enforces a grant only after it is saved, only
  while the job still holds it, and only once the budget's limiter is set up.
