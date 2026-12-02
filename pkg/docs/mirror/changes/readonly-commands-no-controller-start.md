### Changed

- **cli:** Read-only commands no longer start a local controller
  `runs list`, `runs status`, `runs logs`, `runs grep`, `runs stats`,
  `runs timing`, `runs artifacts`, `runs approvals list`,
  `runs annotations list`, `queue list`, `runners list`, `debug show`,
  `repos list`, `repos show`, `schedules list`, `schedules show`,
  `secrets list`, `secrets show`, `pools list`, `subscriptions list`,
  `subscriptions show`, `tokens list` and `operator tokens list` now exit
  nonzero and name the home when no controller is running for it, instead of
  starting a controller and runner there. `doctor` reports
  `local_controller_stopped` and skips its session checks. Commands that run or
  change work still start the controller, and `sparkwing dashboard open` starts
  it on request.
