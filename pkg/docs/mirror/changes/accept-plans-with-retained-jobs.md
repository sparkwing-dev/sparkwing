### Fixed

- **controller (Breaking):** Keep plan acceptance fast as jobs accumulate
  The runs-store schema baseline advances to version 48. The controller
  upgrades existing stores and backs up SQLite before upgrading. See the
  [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-48).
