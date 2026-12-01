### Fixed

- **store:** Find live runs each second without reading run history
  Each second the local controller reconciles the runs it drives, the reaper looks for lost or expired run owners,
  and the local controller counts its executable activity. On SQLite these reads walked every run in history to find
  the few live ones, about 50,000 pages a second on a store of 6,300 runs, so their cost grew with retained history.
  They now start from `idx_runs_live`, the schema 46 partial index of pending and running runs.
