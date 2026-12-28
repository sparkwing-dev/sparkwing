### Fixed

- **controller:** A failed OIDC audit privacy check reports its cause
  Database corruption, lock timeouts, disk errors and lost connections used to
  tell the operator to investigate audit payloads. Only an audit payload that the
  database cannot parse still gives that advice, because the database's own error
  can quote the payload.
