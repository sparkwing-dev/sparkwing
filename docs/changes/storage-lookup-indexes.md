### Changed

- **Storage (Breaking):** Schema 57 adds indexes for retention and shared uploads
  The controller indexes capability expiration and revocation and includes the
  repository in its blob and manifest digest indexes.
  See the [schema 57 upgrade guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-57).
