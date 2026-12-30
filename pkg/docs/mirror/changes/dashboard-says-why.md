### Fixed

- **dashboard:** Failed actions say why
  Cancel, delete and debug release show the controller's reason and hint. A
  server failure without a reason in a team, token, secret or GitHub request
  shows the support contact and request ID. A queue read that fails for another
  reason is no longer blamed on the admission daemon.
