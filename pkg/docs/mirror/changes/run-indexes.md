### Changed

- **store (Breaking):** The runs-store schema baseline advances to version 46 to index live runs and run-list filters
  Schema 46 adds `idx_runs_live`, a partial index of pending and running runs, and `idx_runs_list_filter`, which
  holds the run list's status, SHA, parent and time columns in run-number order. It drops `idx_runs_live_children`, the narrower
  child-run index that `idx_runs_live` replaces. Existing stores upgrade in place and keep their run history.
  Older binaries refuse the upgraded store. See the
  [migration guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-46).
