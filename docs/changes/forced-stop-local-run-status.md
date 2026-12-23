### Fixed

- **daemon:** Recover local run status promptly after a forced stop
  A run could still appear active until its lease timed out. Once the local
  runner and its children have exited, the controller now settles their
  outstanding claims so interrupted work can recover immediately.
