### Changed

- **store (Breaking):** Keep event accounting on a narrow per-run row.
  The controller preserves event order and retained bytes without rewriting the
  run document on each append. The schema baseline advances to version 51.
  See the [upgrade guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-51).
