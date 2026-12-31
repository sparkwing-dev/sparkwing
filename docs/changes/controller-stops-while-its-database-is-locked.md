### Fixed

- **controller:** A controller told to stop while its database is locked stops at once
  A start that found the SQLite database locked ignored a request to stop
  for up to five minutes.
