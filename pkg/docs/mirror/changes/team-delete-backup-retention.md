### Fixed

- **cli:** `sparkwing team delete` states how long backup copies remain
  Sparkwing Cloud keeps automated database backups for 7 days and encrypted
  archives longer. The message points to `docs/account-deletion-retention.md`.
- **web:** The empty Cluster page shows the current runner command
  It names `sparkwing-runner start --config config.yaml`.
