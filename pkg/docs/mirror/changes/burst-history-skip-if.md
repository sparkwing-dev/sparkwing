### Changed

- **admission:** Count local jobs skipped by their own condition in CPU burst history
  An admitted job that ends on a true `SkipIf` contributes the recorded
  duration of its sole attempt. The longest qualifying attempt in the
  window still sets the p99.
