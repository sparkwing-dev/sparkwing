### Changed

- **controller (Breaking):** The runs-store schema baseline advances to version 50.
  The controller upgrades schema 49 stores in place. Compatible owners apply changed rows and current placement to their existing snapshot. Older binaries refuse the upgraded store. See [the schema 50 upgrade](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-50).
