### Changed

- **Storage (Breaking):** Retention sweeps and shared uploads use narrower lookups
  The controller indexes capability expiration and revocation and includes the
  repository in its blob and manifest digest indexes. The schema baseline advances to version 57.
  See the [schema 57 upgrade guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-57).
