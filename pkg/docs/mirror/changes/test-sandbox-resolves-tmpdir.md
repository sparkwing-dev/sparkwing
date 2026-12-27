### Fixed

- **tests:** The shared test sandbox resolves the symlinks in `TMPDIR` on macOS and Linux.
  Tests that compare paths no longer fail under the default macOS temp directory.
