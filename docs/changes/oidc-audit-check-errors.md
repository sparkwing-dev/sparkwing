### Fixed

- **controller:** A failed OIDC audit privacy check reports its cause
  Database corruption, lock timeouts, disk errors and lost connections used to
  tell the operator to investigate audit payloads. That advice now
  appears only for an audit payload that the database cannot parse, and for other
  errors that SQLite reports under the same generic code, such as a missing table.
  The database's own error stays hidden there because it can quote a payload.
