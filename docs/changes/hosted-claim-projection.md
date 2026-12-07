### Changed

- **controller (Breaking):** Hosted claim and scheduling reads are bounded while no other job in the run is awaiting release or cancellation
  The schema baseline advances to version 54. See the [in-place upgrade guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-54).
  Opted-in hosted launchers receive compact bootstrap source metadata for newly accepted work.
  Opted-in hosted Pods receive job-scoped exchange for newly accepted eligible plans.
