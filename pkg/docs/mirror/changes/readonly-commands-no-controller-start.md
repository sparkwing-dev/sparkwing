### Changed

- **cli (Breaking):** Read-only commands no longer start a local controller
  `runs list`, `runs status`, `runs logs`, `runs grep`, `runs stats`,
  `runs timing`, `runs artifacts`, `runs approvals list`,
  `runs annotations list`, `queue list`, `runners list`, `debug show`,
  `repos show`, `schedules list`, `schedules show`, `secrets list`,
  `secrets show`, `pools list`, `subscriptions list`, `subscriptions show`,
  `tokens list`, `operator tokens list`, `operator limits show`,
  `operator warm-capacity show` and `operator object-store status` no longer
  start a controller and runner in the home they resolve. While another
  process is starting or restarting the controller they wait for it; when none
  is running or starting they exit nonzero and name the home. `repos list`
  lists the fleet without last-run columns, and `doctor` reports
  `local_controller_stopped` and skips its session checks. Commands that run or
  change work still start the controller. See the
  [migration guide](docs/migrations/_unreleased.md#read-only-commands-no-longer-start-a-local-controller).
