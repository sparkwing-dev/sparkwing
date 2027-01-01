### Changed

- **config:** `profiles.NAME.default`, `run.routing.route` and `admission.mode: classic` have no advice of their own
  They are still refused, like any other key or value the file does not have,
  but the error no longer names a replacement.
- **cli:** `sparkwing runs logs --grep` and `--sw-` prefixed flags no longer have a hint of their own
  They are still refused, and the general hint still appears.
