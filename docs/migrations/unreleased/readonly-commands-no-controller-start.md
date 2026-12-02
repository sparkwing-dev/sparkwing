## Read-only commands no longer start a local controller

Read-only commands such as `sparkwing runs list`, `runs status`, `runs logs`
and `queue list` no longer start a local controller when none is running. The
changelog entry lists every command this covers. While another process is
starting or restarting the controller, they wait for it. When no controller is
running or starting, they exit with a nonzero status and an `unavailable`
error that names the Sparkwing home they resolved, for example:

```text
no local controller is running for home /home/user/.sparkwing (default under HOME)
```

The home ends in `(from SPARKWING_HOME)` when that variable selected it and in
`(default under HOME)` when Sparkwing used its default location.

This affects scripts and agents that relied on a read to bring the controller
up, such as a status check that runs after a reboot.

Start the controller for the same home before those reads with
`sparkwing daemon start`. It prints the home it started and does nothing when a
controller already answers. To keep the controller running across logins and
reboots, run `sparkwing daemon install` once on Linux or macOS; it installs a
login service. Windows refuses `daemon install`, so run `sparkwing daemon start`
there instead. Commands that run or change work, such as `sparkwing run`, still
start a controller on their own.
