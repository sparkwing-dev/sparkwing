### Fixed

- **controller:** A failed-only retry of a pipeline with generated jobs runs its failed generated jobs again
  A retry reuses a successful generator job without claiming it, so the reused copy has generation 0. The expansion route refused that generation with `policy_missing`, so the retry's run host stopped before any generated job ran, and the run ended as `owner execution lost` once the owner lease expired. The route and the run snapshot now accept generation 0. The store still accepts it only from a reused source that finished successfully and still owes its expansion.
