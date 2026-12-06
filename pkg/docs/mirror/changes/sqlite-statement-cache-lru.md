### Fixed

- **controller:** Local SQLite statement caching skips one-off DDL and evicts idle least-recently-used entries when full
  Opening a fresh local store previously filled over half of the 512-statement cache with one-time schema DDL,
  preventing later hot scheduling queries from entering the cache and causing repeated SQLite statement compilation.
  The cache now skips DDL statements and replaces the least-recently-used idle statement when full without evicting
  statements that hold open cursors.
