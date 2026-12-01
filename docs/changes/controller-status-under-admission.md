### Fixed

- **local controller:** Answer status while machine admission waits on the store
  A second `sparkwing run` started while a large run was being planned could fail with "cannot start local
  controller: the daemon accepted the connection and did not answer", and `sparkwing runs status` and
  `sparkwing runs cancel` could stall the same way. Machine admission saves its state while holding the controller's
  lock, so a long store transaction held that lock for seconds, and every request on the controller's socket waited
  for it. Status and readiness checks no longer wait on admission, so they answer within the CLI's one-second probe.
