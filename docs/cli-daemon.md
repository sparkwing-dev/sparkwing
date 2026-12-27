<!-- GENERATED from the CLI command registry by `sparkwing commands --format markdown --output plain`. Do not edit by hand; regenerate with `bash bin/gen-cli-docs.sh`. -->
<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->
# CLI reference: sparkwing daemon

Every `sparkwing daemon` command, flag, and argument, generated from the CLI's own command registry. All command groups are indexed in [cli-reference.md](cli-reference.md).

## `sparkwing daemon`

Inspect and manage the local controller

Inspect and manage the local controller that coordinates runs on this machine.

### Subcommands

- `events` -- Read retained local controller events
- `install` -- Install the local controller as a login service
- `profile` -- Capture a runtime profile of the local controller
- `restart` -- Restart an answering local controller
- `start` -- Start the local controller
- `status` -- Report local controller status
- `uninstall` -- Remove the controller login service
- `stop` -- Stop the local controller

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

### Examples

```sh
# Inspect the local controller
sparkwing daemon status
```

## `sparkwing daemon events`

Read retained local controller events

Read retained local controller events. Filter by run, event kind or age to narrow the output.

Show the newest 50 matching records by default, in chronological order within each page. Positive --limit controls the bounded output; increase it to include older records.

JSON emits event records followed by a page record with truncated. Plain and pretty output warn on stderr when older matching records are omitted. --explain reads the complete run timeline, including descendants, without pagination.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run ID` | Run ID or per-team run number. |
| `--since DURATION` | Show only events recorded within this lookback, such as 30m, 12h, 7d or 2w. |
| `--kind KIND` | Show only events of this kind. Repeatable; comma-separated values are accepted. |
| `--incarnation N` | Show only events from this numbered controller start, the N in the #N.seq column; zero shows every start. Must be at least 0. |
| `--limit N` | Maximum number of records to print, at least one. Raise it to include older records. |
| `--explain` | Print the complete admission timeline for the --run run and all its descendant runs, without pagination. |

### Examples

```sh
# Read events for one run
sparkwing daemon events --run RUN_ID
```

## `sparkwing daemon install`

Install the local controller as a login service

Install the local controller as a login service on Linux or macOS.

Install the local controller as a login service with restart on failure using systemd user or launchd; no socket activation. Refuse Windows, where `sparkwing dashboard open` starts the controller on demand.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing daemon profile`

Capture a runtime profile of the local controller

Capture a CPU, memory, goroutine or contention profile of the running local controller and save it to a private file.

Ask the running local controller for one Go runtime profile and write it to --dest, a new file created with mode 0600; an existing path is refused. The command never starts a controller.

cpu, mutex and block sample for --seconds, 30 by default and at most 60. CPU, mutex and block sampling run only during a capture; the Go runtime always samples heap allocations. Mutex and block profiles accumulate across captures since the controller started; pass an earlier capture to `go tool pprof -base` for the difference. heap, allocs and goroutine are snapshots and take no --seconds. goroutine aggregates identical stacks and records no argument values.

The profile is served only over the controller's private Unix socket to the controller's own OS account, never through the dashboard, a proxy or a hosted controller. One capture runs at a time; a second is refused until the first finishes. Windows is not supported.

A profile names functions, source files and the controller executable's absolute path, which can reveal your home directory and username; review it before sharing it.

JSON emits type, bytes and saved_to, plus seconds for cpu, mutex and block captures; plain emits the saved path.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--type TYPE` | Profile to capture. Values: cpu, heap, allocs, goroutine, mutex, block. (required) |
| `--seconds N` | Sample a cpu, mutex or block profile for this many seconds, at most 60. Must be at least 1. |
| `--dest FILE` | Write the profile to this new file; its parent directory must exist. (required) |

### Examples

```sh
# Sample the controller's CPU for 20 seconds
sparkwing daemon profile --type cpu --seconds 20 --dest controller.cpu.pprof

# Save a heap snapshot
sparkwing daemon profile --type heap --dest controller.heap.pprof
```

## `sparkwing daemon restart`

Restart an answering local controller

Restart the local controller while its runner and held jobs keep running.

The local runner and the jobs it holds keep running through the restart; the replacement controller starts a new runner only when the version changes.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--force` | Replace an existing object. |

### Examples

```sh
# Restart the local controller
sparkwing daemon restart
```

## `sparkwing daemon start`

Start the local controller

Start the local controller for this home, or confirm that one is already running.

Starts the local controller, its dashboard and its local runner for the home this environment resolves, through the same startup that runs use. Prints that home and whether SPARKWING_HOME or the default selected it. Does nothing when a controller already answers.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

### Examples

```sh
# Start the local controller for this home
sparkwing daemon start
```

## `sparkwing daemon status`

Report local controller status

Show whether the local controller is running, stopping or stopped.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

### Examples

```sh
# Inspect local controller readiness
sparkwing daemon status
```

## `sparkwing daemon stop`

Stop the local controller

Stop the local controller, dashboard and runner after held work drains. A stop that exceeds its wait continues draining in the background.

Stops the local controller, its dashboard and its local runner. The runner first stops claiming new runs, and finishes the runs it already holds, including their jobs that have not started. If it still holds a run at the end of the stop wait, the command exits nonzero and names the runner. The controller exits on its own once the runner does; `sparkwing daemon status` reports `stopping` until then. A held job waiting on a child run that no runner has claimed keeps the runner waiting until `--force`. With `--force`, abandon held work and wait for the local processes to exit. The next run, schedule or `sparkwing dashboard open` starts the controller, dashboard and a new runner again.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--force` | Abandon held work and stop the local runner immediately. |

### Examples

```sh
# Stop the local controller, dashboard and runner
sparkwing daemon stop
```

## `sparkwing daemon uninstall`

Remove the controller login service

Remove the local controller's login service registration.

Remove the controller login service; Windows starts the controller on demand.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
