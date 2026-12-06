### Changed

- **store (Breaking):** The runs-store schema baseline advances to version 53 so authentication finds its credential by index
  Every authenticated request reads its subject's root capability. Without an index on the subject, that read
  scanned every capability of the team, including a week of per-job awards on a busy controller. Schema 53 adds
  `idx_capabilities_subject_root`. Existing stores upgrade in place and keep their history. Older binaries refuse the
  upgraded store. See the
  [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-53).
- **controller:** Committing or checking a blob the caller uploaded itself no longer reads other records of that digest
  The uploader's own receipt already authorizes the commit, so the controller no longer lists every record sharing the
  digest first. Every job's empty output shares one digest, so that list grew with the repository's whole history.
