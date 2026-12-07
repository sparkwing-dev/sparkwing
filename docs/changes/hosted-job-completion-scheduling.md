### Changed

- **controller:** Hosted job completions skip the full scheduling read when the run still has active work and no job needs a decision
  See the [schema 55 migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-55).
  The schema baseline advances to version 55.
