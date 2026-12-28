### Fixed

- **cli:** `sparkwing team delete` no longer says every backup copy is gone in about 7 days
  Sparkwing Cloud keeps automated database backups for 7 days and encrypted
  archives for longer. The message points to `docs/account-deletion-retention.md`.
- **web:** The empty Cluster page names a runner command that exists
  The command is `sparkwing-runner start --config config.yaml`.
