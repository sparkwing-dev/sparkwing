### Changed

- **store (Breaking):** The runs-store schema baseline advances to version 49 to index due work
  Existing stores upgrade in place and keep their run history. SQLite also
  initializes maintained queue counts. Older binaries refuse the upgraded store.
  See the [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-49).
