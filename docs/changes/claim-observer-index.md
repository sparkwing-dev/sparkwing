### Fixed

- **store (Breaking):** Advance the runs-store schema from 44 to 45 and index
  recent runner observations used during placement. Existing stores upgrade
  in place and keep their run history. Older binaries refuse the upgraded
  store. See the [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-45).
