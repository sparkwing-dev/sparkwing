### Added

- **sdk:** `sparkwing.CodeName(ctx)` and `codeName()` read the run's code name inside a job or step body and its callbacks, from an engine that reports one
  They fail with the reason when the run has no name, and fail elsewhere, for example during plan construction. An engine that reports no code name makes them fail with "this engine does not report a code name".
