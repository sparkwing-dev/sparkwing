### Fixed

- **Local controller:** Keep exclusive ownership and executable authorization across
  controller upgrades. A managed home retains one serving executable and one
  restore executable and checks the selected executable before opening SQLite.
