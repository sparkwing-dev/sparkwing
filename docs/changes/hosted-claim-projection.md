### Changed

- **controller (Breaking):** Hosted controllers support opt-in bounded scheduling and compact exchange
  The schema baseline advances to version 54. See the [in-place upgrade guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-54).
  Opted-in hosted launchers receive compact bootstrap source metadata for newly accepted work.
  Set `SPARKWING_BOUNDED_SCHEDULING=1` to validate only the touched job rows on eligible transitions until full settlement checks.
  Set `SPARKWING_COMPACT_EXCHANGE=1` to let opted-in hosted Pods fetch job-scoped documents verified against the compact projection. Both switches default to off.
