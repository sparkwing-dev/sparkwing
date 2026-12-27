### Fixed

- **pipelines:** An approval whose skip predicate quotes a database lock error now fails
  When a `SkipIf` predicate on an approval failed with a message containing
  `locking protocol` or `SQLITE_PROTOCOL`, the run host took it for a fault in its
  own store and ended the evaluation without recording a result. The approval now
  fails with that message, as it does for any other predicate failure.
