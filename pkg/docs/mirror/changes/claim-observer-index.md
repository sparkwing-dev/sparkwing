### Fixed

- **store (Breaking):** The runs-store schema baseline advances to version 45 to index
  recent runner observations used during placement. Existing stores upgrade
  in place and keep their run history. Older binaries refuse the upgraded
  store. See the [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-45).
