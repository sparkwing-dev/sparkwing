### Fixed

- **dashboard:** A refused sign-in, sign-out or write answers with the documented JSON error
  A local dashboard sign-in, sign-out or write that does not name the dashboard's
  own origin, a write to a read-only dashboard and an oversized sign-out were
  refused in plain text. A request from an origin the dashboard does not allow is
  still refused in plain text. Status codes are unchanged.
