### Fixed

- **cli:** An interrupted or dropped artifact download no longer reports an integrity failure
  `sparkwing runs artifacts --path` answered Ctrl-C, a lost connection or a full
  disk with `integrity_failure` and a hint to ask the controller operator to
  restore the stored artifact. An interrupted download now reports `cancelled`,
  and a lost connection or full disk reports its own error. Wrong contents are
  still an integrity failure, even when the connection drops after them.
