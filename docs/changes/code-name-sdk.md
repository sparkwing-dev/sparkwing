### Added

- **sdk:** `sparkwing.CodeName(ctx)` and `codeName()` read the run's code name inside a step body, from an engine that reports one
  They fail with the reason when the run has no name, and outside a step body. An engine that reports no code name makes them fail with "this engine does not report a code name".
