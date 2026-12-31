### Fixed

- **dashboard:** Failed actions say why
  Cancel, delete and debug release show the controller's reason. When the
  controller itself fails, team, token, secret and GitHub pages show a support
  contact and a request ID to quote.
- **dashboard:** Queue blames the admission daemon only when the daemon is silent
