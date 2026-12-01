### Added

- **cli + controller:** `sparkwing daemon profile` captures a runtime profile of the local controller
  `--type` selects `cpu`, `heap`, `allocs`, `goroutine`, `mutex` or `block`,
  and `--dest` names a new file written with mode 0600. Timed profiles sample
  for `--seconds`, 30 by default and at most 60. The controller serves profiles
  only on its private Unix socket to its own OS account and runs one capture at
  a time; CPU, mutex and block sampling run only during a capture. Linux and
  macOS only. See
  [Profiling the local controller](docs/local-execution.md#profiling-the-local-controller).
