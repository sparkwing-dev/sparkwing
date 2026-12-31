### Fixed

- **controller:** `sparkwing daemon stop --force` on Linux no longer fails when a runner exits before the kill
  The stop decided from the wording of a `systemctl` error whether the runner was
  gone. It now lists the runners again. If systemd keeps refusing to kill a
  runner, the command shows the reason after five seconds.
