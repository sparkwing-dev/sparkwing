### Changed

- **store (Breaking):** The runs-store schema baseline advances to version 53 to index local peer capabilities
  The controller can find a local peer's root capabilities in creation order without scanning the team's job awards.
  Existing stores upgrade in place and keep their history. Older binaries refuse the upgraded store. See the
  [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-53).
- **controller:** Blob record commits skip the digest history lookup when the uploader's receipt authorizes the commit
  The data-write check also skips that lookup when it finds the caller's receipt. Empty outputs share a digest, so
  looking up other records for an empty output grew more expensive as jobs finished.
