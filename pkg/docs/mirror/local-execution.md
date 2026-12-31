# Local execution

`sparkwing run` runs locally by default. Explicit routing can select Cloud execution or a Cloud-owned overflow run hosted on this machine. `pipeline trigger`
submits it to a controller. Both placements use the shared run and job hosts,
sealed inputs and matching SDK engine.

On a cold shared local start, the invoking CLI starts the controller before
handing the pipeline to its pinned engine. This keeps store ownership with the
installed CLI across SDK pins and daemon stops. The installed CLI must support
the store's schema; an incompatible CLI refuses before handing off the run.
A `--route burst` run starts the invoking CLI's local controller before engine
handoff even when Cloud accepts the run, because it may fall back to local
execution if Cloud is unreachable.
Standalone CI keeps its controller in process under the selected engine.

Intake and hosts derive plan placement from the sealed request. Local runs,
local triggered runs, runner-hosted runs, launcher runs, `--runner here` and
GitHub Actions use the same capability table for initial plans and expansions.

Replayable run intake with an idempotency key retries controller connection
failures and temporary unavailability for up to 30 seconds so a daemon restart
can finish. A shorter caller deadline still applies. Here intake cannot be
replayed because its host credential is issued only once.

If the pipeline's `go.mod` replaces the Go SDK, Sparkwing uses the installed CLI's
engine and warns that engine pinning is off for that run. The shared installer
builds the replacement locally. Local preparation retains that engine's exact
executable so an older compatible runner can execute the accepted build.

Local Go runs reuse their executable while source and captured build inputs match.
Reusing the binary skips dependency preparation and compilation. On a miss,
Sparkwing resolves imported packages with `go list -deps`, then hashes the prepared
checksums and builds the executable.
Preparation uses the build's selected toolchain, workspace and sparks overlay.

The commands bind sealed intake to the shared controller, source, private
environment, storage and host services. The local queue, foreground local hosts
and here hosts use the runner's HTTP host composition. Each host presents its
execution award for state, logs and storage, including over the private API
socket. Source bundle downloads keep the selected controller's transport. Captured local environments come from
the run's sealed snapshot. Owner evaluation delegates a fresh SDK process from
the live owner lease. It keeps the evaluated job separate from that lease and
creates no work attempt. Each service call rechecks that job's persisted source
fence and declared output edges. A separately awarded eval process uses its own
eval lease.

When a cache profile is selected, each local host opens it using the captured
environment, including jobs claimed independently of their owner. The profile
credential permits verified cache reads. A selected publication profile receives terminal
history after the owner host closes its jobs and log uploads. Publication errors
warn without changing the local execution result.

Each executable local job receives an award through the shared claim matcher.
Each job process receives a fresh credential from its own store-issued node award.
The private API preserves the owner and node claim identities so the host can
check their relation before starting the process.

Native execution evidence remains with the integration suite. See [rewrite integration](architecture.md).

The old `pkg/localws` server, trigger-consumer election and `RunHosted` entrypoint
are removed with their state, admission, logging and child-dispatch backends.
They cannot serve as a fallback for missing native controller or host bindings.

Controller request logs identify the client class. Local socket requests also include the connecting process ID when the OS supplies one. The PID belongs to the process that opened the connection.

## Execution commands

```bash
sparkwing run build-deploy
sparkwing run deploy -- --environment staging
sparkwing pipeline trigger build-deploy --profile prod
```

Engine flags precede `--`. Pipeline and job arguments follow it. Local `run`
uses this machine's controller unless you pass `--route cloud` or `--route burst`. On `run`, `--profile NAME` requires one of those routes. A profile
selects the controller for `pipeline trigger`, run observations and management.

| Invocation | Execution and records |
| --- | --- |
| `sparkwing run build` | The local runner hosts the run. The CLI follows its logs and outcome. The local controller owns its records. |
| `sparkwing run build --detach` | The local runner hosts the queued work. The CLI returns after intake. |
| `sparkwing run build --publish work` | The CLI hosts the run and waits for publication to finish or report a warning. |
| `sparkwing run build --allow-unadmitted` | The CLI hosts the run with its own exclusive in-process controller. |
| `sparkwing run build --route cloud --profile prod --detach` | Cloud plans and runs jobs independently of the submitting terminal. |
| `sparkwing pipeline trigger build --profile prod` | The selected controller queues the run for an eligible runner or launcher. |
| `sparkwing pipeline trigger build --profile prod --runner here --reason repair` | This CLI hosts the controller's named here run. |

`--dry-run` records a completed preview as `dry_run` and exits zero.
`runs stats` counts completed previews separately as `dry_run` and excludes them
from the applied success percentage. A failed or cancelled preview keeps that outcome. Steps run their declared dry-run
body or their `SafeWithoutDryRun` body. Other step bodies are skipped.

`--workers N` bounds simultaneous local foreground job executions. Jobs waiting
for a worker remain available to the scheduler without consuming a local claim.
`--start-at` keeps a step and its descendants; `--stop-at` keeps a step
and its ancestors. Together they select the dependency paths between the bounds,
not an interval in declaration order. A job containing neither bound runs all
its steps. A range selecting no steps in a job fails before work starts, even
if another job has runnable steps. For parallel checks, omit both bounds to run
the full gate, or use the same step for both bounds to run one check. Use
`--only` to select jobs and their dependencies.

For an ordinary foreground local run, Ctrl-C requests cancellation and keeps
observing until the run finishes and its logs drain. A second interrupt detaches
the CLI. Execution and cleanup remain with the runner. Standalone and
foreground publication retain their CLI host. Their first interrupt requests
cancellation while that host drains, and a second stops hosting and observation.

An explicit empty `--cache-from=` disables `run.cache_from` from the machine
file. Profile access is checked before intake. Each executing host uses a
temporary repository reader for verified default-branch records, authorized
by a member with the editor role or above. The credential follows the profile's
live membership and revocation and is revoked when the host closes.

`--publish P` uploads completed local job results, artifacts and retained logs
to profile P. Publication creates history with local provenance and no execution
claim. A publication error prints a warning and preserves the local verdict.
Foreground publication stays in the CLI so its cleanup, upload and warning finish
before the command returns. Background local runs publish when their runner host
closes. Published history excludes the private shell environment snapshot,
including its variable names and digest.

Local schedule registration, pins, timer installation and `__tick` use the
controller and lifecycle services. Timers carry their absolute state home into
resolution. Scheduled runs enter the same local runner queue.

## Local execution

The local controller owns one home, its SQLite store, admission, queue and
browser dashboard. Commands that run or change work start it on demand.
Commands that only read, such as `runs list`, `runs status`, `queue list` and
`doctor`, never start it: with no controller running for the resolved home,
they name that home and exit nonzero, and `doctor` reports
`local_controller_stopped`. `sparkwing daemon start` starts the controller for
the resolved home and prints that home and whether `SPARKWING_HOME` or the
default selected it; it does nothing when a controller already answers.
Ordinary foreground runs without
publication and detached submissions enter its queue. The local runner owns
their SDK processes and output pipes. The CLI submits and observes through the
controller API.

Standalone runs and foreground publication keep their CLI host, whose first
trigger claim is reserved so the queue cannot take it between submission and
hosting. Only standalone owns an in-process controller. Foreground publication
uses the shared controller. Remote `--runner here` also keeps its CLI host.
SDK processes declare and execute work through protocol v2. They do not open the
controller's database.

Startup reconciles orphaned work and starts the private API before consumers.
Readiness does not wait for pipeline compilation or source preparation.
Ordinary local runs start or wait for the controller while preparing their
source. Submission waits for source validation and rechecks controller readiness,
including when the controller retired during preparation.
A preparation failure or an interrupt cancels and joins the startup request
before cleanup. A controller and runner that already started keep running and
retire after 20 idle minutes, like any private-home controller.
Standalone runs start their in-process controller after source preparation.
Other local API commands that run or change work and schedule timers use the
same startup operation. A startup failure reports why the local controller could
not start before any request is submitted. Read-only commands and `doctor` never
use it; they wait while another process is starting the controller and
otherwise report that none is running.

The controller is the only writer of the shared store. Reads, cancellation,
retry and doctor use its API too. The controller's route policy and wire
contract also apply to `api.sock`. A transport retries only operations the
registered route marks safe to replay. A lost one-time award is never replayed
automatically.

Run listing uses the same public details as single-run status. Filters apply
before the page limit. Continuation cursors retain the filters and the initial
run-number boundary, so runs created between pages do not displace older runs.
Each page checks current authorization and reads signed engine policy notices.

Run and job log reads return tagged JSON pages to the CLI. Each output record
names its persisted attempt or owner unit. Resume cursors retain the selection
and progress for each subject. An idle follow poll returns no repeated output.
Completion requires terminal state and final persisted segments. A cursor never
replaces the store's authorization check for those segments.
Ordinary foreground status observation and followed logs reconnect through interrupted
or temporarily unavailable controller reads. Logs keep their last cursor, so
reconnecting does not repeat output. Permission, protocol and integrity refusals
remain errors. Once the host confirms a terminal outcome, a transport failure in
log observation prints a warning with the retained-log command and preserves
the run's exit status. Observation reconnects do not resubmit the run or claim its work.

Cross-run log search uses the same persisted subjects and authorization. Run
filters apply before the run limit. A page can contain no matches and still
carry a continuation cursor. The cursor keeps the initial run-number boundary
and any unfinished subject, so later runs cannot displace older candidates.
`--max-matches` limits each subject. Zero returns all matches across pages.

### Who hosts the daemon

The local controller is wingd. These commands inspect or manage its lifecycle:

```bash
sparkwing daemon status -o json
sparkwing dashboard open
sparkwing dashboard status
sparkwing doctor -o json
```

The controller checks `wingd/d.log` each minute. When it exceeds 1 MiB, the
controller saves up to the last 2 MiB in `d.log.1` and truncates the active
file. Older archives move through `d.log.2` to `d.log.5`, for a total archive
limit of 10 MiB. Inherited descriptors continue writing to the active file. A write
between the copy and truncation can be lost.

Daemon status, stop and restart use the shared local lifecycle. JSON reports
`state`, `version`, `pid`, `installed` and the four activity counts. While the controller
cannot read its active work, JSON leaves out `activity` and pretty output says
`activity: unknown`, so old counts never pass for current ones. `state` is
`running`, `stopping` while a stop waits for its runner, or `stopped`. A running
controller also reports `runner`: `starting` until its first runner check, then
`running` or `unavailable`. An unavailable runner adds `runner_error` and
`runner_hint`, and pretty output prints them on its `runner:` line.
They report the dashboard apart from the controller: `dashboard` is `serving`
or `not_serving`, and while it serves, `url` is its address. Pretty output
prints a `dashboard:` line either way. Every shared controller serves the
dashboard from the moment it starts, however it started, at `dashboard.address`
from [config.yaml](machine-config.md#dashboard), `127.0.0.1:4343` by default.
`sparkwing dashboard open` starts the controller when none runs, then mints the
sign-in link. When the address is taken, the controller keeps admitting runs
without a dashboard, and status reports the bind error as `dashboard_error`; it
never moves to another port. `sparkwing daemon stop` stops the controller and
its dashboard together and retires the local runner: the runner stops claiming
new runs and finishes the runs it already holds, including their jobs that have
not started. New runs wait for the next controller. If the runner still holds a
run when the stop wait ends, the command exits nonzero and names the runner. The
controller exits on its own once the runner does. A held job waiting on a child
run that no runner has claimed cannot finish, because the child is a new run;
end that stop with `--force`. A held run waiting for an approval also keeps the
stop waiting, because `sparkwing runs approvals approve` needs a running
controller. So does a held run paused for debugging, because
`sparkwing debug resume` needs one too. Until the controller exits, commands
that need the controller, `sparkwing runs cancel` included, wait briefly and fail
with "the local controller is still stopping". Run `sparkwing daemon stop --force` to abandon held work immediately. The
command waits for the runner, controller and dashboard to exit, and the
controller recovers abandoned jobs as it would after a runner crash.
`sparkwing daemon restart`
leaves the runner and its jobs running. A runner stop ignores only its own
watch or drain cancellation; lifecycle failures remain errors, including when
they occur alongside cancellation. Other cancellations remain errors, even if
they are returned after the owner stops.
Stop and restart also report `stopped`, `restarted` and `previous_version`.
Plain output is the resulting state. Store and API diagnostics come from doctor.
Doctor also sweeps stray step sessions through the controller. A successful
cleanup whose run was pruned reports an unrecorded-outcome warning and succeeds.

Restart preserves a stopped controller. An answering installed controller on the exact
installed version stays running unless `--force` is selected. Restart always
replaces a running on-demand controller so it reloads machine settings. Replacement waits
for shutdown before starting the installed executable with the same home,
dashboard address. An incomplete drain or unready replacement
returns an error without a success receipt. On Linux and macOS, jobs held by the
local runner keep running through the drain, including jobs waiting on child
runs, and requests the old controller abandons are retried against its
replacement. A controller from v0.69.2 or earlier answers abandoned requests as
internal errors, so restart one of those when no runs are active. A replacement
that upgrades the store's schema first copies it, as described in
[Schema compatibility](backup-restore.md#schema-compatibility).

A client reuses a running compatible daemon regardless of release or source-build
version. A repo-pinned CLI leaves the shared daemon and its active runs running.
A protocol mismatch fails with both versions. If the daemon's protocol is too
old, install a supported release with `sparkwing update`, then run
`sparkwing daemon restart --force` when no runs are active. For an unreleased
build, install that build before restarting.

Same-major builds with different wire behavior are refused because an older
daemon can ignore fields such as nonblocking admission and queue work that must
start immediately. This refusal leaves the daemon running. When no runs are
active, run `sparkwing daemon restart --force` with the required build, or use a
separate `SPARKWING_HOME`.

The controller in the OS account's `~/.sparkwing` remains running while idle. An on-demand
controller for another home exits after 20 minutes with no active runs, queued
work, connected clients or runner-held work, and retires its supervised runner.
Runner control polling and socket liveness probes do not count as client activity. The controller log
records the home and idle duration. The next CLI call starts a fresh controller.
A controller that cannot read which work is active keeps running and never
counts as idle. It logs the failure at most once a minute and retries every
second. Until a read succeeds, `sparkwing dashboard status` shows the last
known counts.
A `.sparkwing` directory under an overridden `HOME` counts as a private home.
Symlink aliases of the account default remain persistent. Account-home lookup
uses the OS account record. On pure-Go builds, LDAP/NSS accounts absent from the
local passwd file may fall back to `HOME`; that home then remains persistent.
If the account home cannot be identified, automatic exit is disabled.
Installed login services remain running while idle. `sparkwing daemon stop`
stops a controller explicitly.
Linux and macOS support an installed login service through `daemon install`.
The service retains the installing caller's home, config and secrets-key file
paths. Every generated systemd or launchd definition pins
`SPARKWING_SECRETS_KEY_FILE`, including definitions upgraded by a machine
update. Installation refuses
`SPARKWING_SECRETS_KEY` and `SPARKWING_SECRETS_PREVIOUS_KEY` values because native
service definitions are not secret stores. Reinstall after changing those paths.
A new home creates `$SPARKWING_HOME/secrets.key` on its first seal, including
controller startup, with mode `0600`. Separate homes create separate keys.
An explicit `SPARKWING_SECRETS_KEY_FILE` still selects that file. An existing
`~/.sparkwing` home's existing config-directory key wins over a home-local
key when no selector is set. A redirected home never falls back to that config key. If an older
redirected home used it, set `SPARKWING_SECRETS_KEY_FILE` to its existing file
before restarting. A wrong or missing key names the selected file and this
override. A malformed sealed value fails without a key repair.
Preserve the key with the home's backups. A home holding sealed data without
its key refuses to replace it.

Windows supports the foreground controller. Machine updates refresh managed
controller and schedule units together. An update also replaces a running
on-demand controller through the restart lifecycle, preserving held local-runner
jobs. A stopped controller stays stopped. See [updates](updates.md) and
[local dashboard](native-mode.md).

On Linux and macOS, the controller starts a separate local runner after its API
is ready. A successor controller reuses a live runner with the same executable
build. A runner roll starts a successor and stops new claims on the old instance.
The old runner keeps its held jobs, uploads and terminal acknowledgements until
they finish. A healthy drain has no kill deadline. Controller replacement does
not cancel these runner processes. Existing execution leases still apply during
an outage. A runner exits on its own once no controller has accepted a
connection on the home's socket for 10 minutes, or for 1 minute when its state
home is also missing on every check. While the socket accepts connections the
runner keeps running, even if its home is briefly missing. When it exits, its
service stops and kills the jobs it still holds. The next `sparkwing` command
starts a fresh controller and runner. An idle local runner's claim waits at the controller, which answers
as soon as a commit makes work claimable, or empty after 10 s. The runner then
claims again at once, so a run submitted to an idle runner starts within
milliseconds of intake. An idle machine sends one claim and records the runner
as live once every 10 s. A waiting claim also wakes when a job's
concurrency-group queue timeout runs out, which settles that job. While the
runner holds work, such as a run's trigger, it polls every 500 ms instead, so a
job the plan releases starts within half a second. Shared controllers never hold
claims, and unlike them the local controller never advises an idle runner to
poll less often.

A run's owner with nothing to start waits on one snapshot read that the
controller holds open, on the local and shared controllers alike. The
controller reads the run again when something may have changed it: a change to
the run's or a job's state (no sooner than 250 ms after its last read), a
revoked credential or ended session, the end of the owner's lease or of any
credential in its ancestry, or a placement clock such as a ranking window, a
preference hold or a concurrency-group queue timeout. Events such as step
reports and logs do not count as changes. While a job is ready but may not yet
run on its owner, the controller also checks only that job's placement every
second and after another run of the team changes, because runner observations
and free slots, credit standing, settings, labels and writes by another process
carry no signal; it reads the run in full once the job may run. A read answers
only when something the owner acts on changed: a run or job sequence, a seal,
an accepted expansion or a job's permission to run on its owner. Otherwise the
read answers unchanged after 25 s and the owner asks again, so a waiting owner
sends about 2.4 requests a minute in either state. Writes by another process,
such as `sparkwing-controller admin`, and changes that take a job's permission
away show at the latest when the read answers. A controller that holds 256
reads for a team, or 4096 in all, answers further reads at once, and those
owners read every 2 s. An owner whose team is over its request budget waits as
the controller advises and keeps following.

A systemd-booted Linux host requires a working user manager. Each runner has its
own systemd user service and cgroup, separate from the controller. macOS and a
Linux host without systemd use a separate process session and stdio, so the
runner has the login session, keychain access and privacy permissions of whatever
started the controller. If macOS jobs need the desktop session, for example to
sign code, install the controller with `sparkwing daemon install` or start it
from the desktop rather than over SSH. On Windows the controller starts the
runner as a separate background process.

A runner that cannot start does not stop the controller. Runs the CLI hosts,
including `--allow-unadmitted`, keep working. The controller retries with
backoff of up to a minute and logs each attempt. While no runner can start,
`sparkwing run` refuses new runs with the cause and a fix instead of queueing
them, `sparkwing daemon status` prints the cause on its `runner:` line, and
`sparkwing doctor` reports a `local_runner_unavailable` finding. Jobs already
queued wait for a runner.

On a systemd host the runner and, when sparkwing itself runs inside a systemd
service (`INVOCATION_ID` is set), the controller's own scope need a reachable
user manager. Without one, commands say so and name the fix: check
`systemctl --user status` from a login session, or run
`loginctl enable-linger $USER` once for SSH and service sessions. A controller
keeps the environment it started with, so after the fix run
`sparkwing daemon stop` from the repaired session; the next command starts a
controller that can reach the manager.

Installation drains and joins the existing owner before activating the managed
service, then waits for the successor to acquire the same home and become ready.

### Profiling the local controller

When the controller uses more CPU or memory than its work explains,
capture a Go runtime profile of it and read it with `go tool pprof`:

```bash
sparkwing daemon profile --type cpu --seconds 20 --dest controller.cpu.pprof
go tool pprof -top controller.cpu.pprof
```

`--type` selects `cpu`, `heap`, `allocs`, `goroutine`, `mutex` or `block`.
`cpu`, `mutex` and `block` sample for `--seconds`, 30 by default and at most
60. The others are snapshots. `goroutine` aggregates identical stacks and
records no argument values. CPU, mutex and block sampling run only during a
capture; the Go runtime always samples heap allocations. Mutex and block
profiles add up every capture since the controller started, so compare two
captures with `go tool pprof -base first.pprof second.pprof`.

One capture runs at a time; a second request is refused until the first
finishes. The command never starts a controller. It writes `--dest` as a new
file readable only by you and refuses an existing path. The controller serves
profiles only on its private Unix socket to its own OS account. The dashboard
address, a dashboard proxy and hosted controllers never serve them. The command
runs on Linux and macOS; Windows is not supported. A profile names functions,
source files, allocation sizes and the controller executable's absolute path,
which can reveal your home directory and username, so review it before sharing
it.

### Running with no daemon available

`sparkwing run <pipeline> --allow-unadmitted` runs the same controller runtime
in process for standalone CI. Give it a private `SPARKWING_HOME`. Its admission
queue belongs to that process; it does not join another controller's machine
admission queue. It retains run and job concurrency rules. It cannot detach or
use Cloud routing. The CLI closes its API client before draining and joining its
controller, so unused client connections cannot turn a successful pipeline into a
shutdown timeout.
It must not open a home another controller owns. An unavailable or incompatible
shared controller is an error, rather than permission to open its database in a
second process. Startup reconciliation and shutdown draining belong to the
runtime in both modes.

A local run has no default execution deadline. Queue wait, job execution,
approval wait and owner liveness have separate meanings. See [limits](limits.md).

## Detaching a run so it outlives the terminal

```bash
sparkwing run nightly-report --detach -o json
sparkwing runs status --run RUN_ID
sparkwing runs logs --run RUN_ID --follow
sparkwing runs cancel --run RUN_ID
```

Detachment queues the sealed request with the local controller and returns
without following its execution. The local runner consumes the work and owns
its execution cleanup. The controller owns admission and orphan recovery. A
separate user-managed consumer is not required. A successful submission receipt
identifies the allocated run. It does not prove that execution has started.

`--idempotency-key` gives repeated detached submissions one durable identity.
`--request-id` is a tracing field retained through intake and retry. The
detached JSON receipt includes it as `request_id`. It does not deduplicate work. JSON receipts
exclude raw arguments, captured environment values, private bearers and seal
hashes. A log path is reported only when it exists.

### Making a retry safe

```bash
sparkwing run deploy --detach --idempotency-key deploy-2026-10-15
sparkwing runs retry --run RUN_ID --failed
sparkwing runs retry --run RUN_ID --all-jobs
```

Submission idempotency belongs to intake's transaction. The same key and body
return the original receipt. A conflicting body fails. An ambiguous submission
does not authorize the caller to invent another run's authority.

A run started from a checkout with uncommitted changes cannot be retried, with
`--failed` or `--all-jobs`, from the CLI, the API or the dashboard. Such a run
reads the checkout in place and Sparkwing does not save the changes, so a retry
would run whatever the checkout holds now or, after a new commit, the original
commit without the changes. Start a new run with `sparkwing run` and the same
arguments instead. To get a run you can retry, commit first, or run a commit with
`--ref HEAD`. The check happens once, when the run is submitted. A child run at its parent's
revision inherits the answer. Automatic attempts within a run are unaffected, and
so are runs of `--ref` commits and uploaded `--working-tree` snapshots, which
Sparkwing can replay exactly.

Staged, unstaged and untracked files count as uncommitted, and so do changes
inside a submodule, even one that Git is configured to ignore. Sparkwing does not
see files that Git ignores, whether through `.gitignore`, `.git/info/exclude` or
your global excludes file, or edits to tracked files hidden with
`git update-index --skip-worktree` or `--assume-unchanged`. Sparse checkouts set
skip-worktree themselves, so it does not mean a file was edited. A run with only
such edits can be retried, and the retry may read them as they are now or not at
all.

A run started from a clean checkout can be retried, and the retry runs the commit
the run started from. While that commit is checked out with no uncommitted
changes, the retry reads the checkout in place, so ignored files such as
`node_modules` are there. Otherwise it uses a separate checkout of the commit,
which has no ignored files and no files that earlier jobs left behind. That
includes a checkout that is only changed because the pipeline wrote a file Git
does not ignore. The choice is made once: every job of the retry, and every child
run at its revision, reads the same source. When a retry reads the checkout in
place, do not edit it until the retry finishes.

A run does not say whether its checkout had uncommitted changes if it was
recorded by an earlier version, by a controller from an earlier release, or by a
pipeline pinned to an earlier engine. Its retry is accepted and also runs the
recorded commit, without any changes the run had.

A retry keeps the original request, source, captured environment and accepted
plan. It records the retrier separately. `--failed` reuses authorized successful
work. `--all-jobs` executes the complete plan. Application retries within a job
keep the same claim and increase the attempt ordinal. Lease loss follows the
separate recovery rule in [scheduling](scheduling.md).
When the original plan is already accepted and controller-dispatched, the retry
becomes controller-owned during intake. It schedules the preserved plan without
starting another planning owner. The controller materializes reused jobs as
successful with zero attempts and copies their outputs and artifacts into the
new run for dependents. Reused jobs receive no execution claim. If a source
result has expired, was deleted, cannot be copied within the retry's data scope or no
longer matches the job, the job executes again. Reuse is decided when a job's dependencies finish, so a job never
reuses its earlier result while a job it needs runs again.

### Publishing a foreground run handle

```bash
sparkwing run build --run-handle-file /tmp/build-run.json
```

The run handle identifies the run for observations and cancellation. It carries
no credential. The CLI writes it once at intake with `schema_version`, `run_id`
and `pipeline`, and never updates it; read the run's current state with
`sparkwing runs status --run RUN_ID`. `-o` chooses pretty, JSON or plain output for foreground
and detached commands. List commands emit one JSON record per line.

## Which checkout runs

Intake seals source identity and the exact commit before execution. Acquisition
uses that identity, rather than looking up a branch head again. Repository
identity identifies the namespace. It does not grant permission to clone it.

`--ref` selects the local execution revision. `--pipeline-ref` selects the
pipeline's source revision. A declared pipeline source and an explicit pipeline
ref must agree. Resume and retry use the persisted selection. They do not replace
it with the caller's working tree or current machine settings.

Both flags resolve before inspection and building. The selected execution
checkout supplies the project configuration. Its configured entrypoint selects
the SDK declaration, while pipeline code can come from the separate source
revision. Trigger inspection uses the same execution and code commits as hosting.
A local schedule resolves pins such as `source: origin/main` before sealing each
run. The pipeline alias remains in run context and output.

A `source:` pin that is a full commit ID keeps the run's sealed identity. A
branch or tag pin, such as `origin/main`, runs code whoever can push that ref
chooses, so unless it resolves to the execution commit itself the run is sealed
as asserted: its OIDC token claims `trigger:manual` with no `ref` or `sha`,
it receives no reserved pool, and it writes under its own fetched cache scope.
It still reads its repository's pipeline secrets and its token still claims
`repository_id`, because the controller fetches its code from the repository;
see [secrets](secrets.md). Pin a full commit to keep an App, schedule or Actions
run's identity. See [OIDC](oidc.md#what-each-value-proves).

The pinned Go or TypeScript SDK selects its matching verified engine before SDK
installation, describe, planning or execution. Each machine fetches that release
once from GitHub Releases and verifies it. Pipeline binaries are built and
cached on the executing machine. Local execution does not fetch prebuilt
pipeline binaries from a controller. See [repository upgrades](cli-pipeline.md#sparkwing-pipeline-upgrade).
For an uploaded Go pipeline, the runner installs the SDK from the acquired
snapshot before planning. An upload with a local SDK replacement must include
that replacement's source.

Local preparation selects Go or TypeScript from the selected checkout's pipeline
directory before intake. A malformed manifest fails preparation. Accepted runs
retain the SDK identity in their sealed engine.

Jobs of a run of a commit share checkouts under `runs/RUN_ID` in the Sparkwing
home. The local controller deletes them once the run has been finished for an
hour and none of its jobs still holds or waits for the machine. It checks every
ten minutes while it runs and deletes the checkouts of at most 100 runs each
time. A checkout that another run was started from stays until that run has
been finished for an hour too. Retrying that other run later fails, because its
source is gone. Files that jobs left in a checkout go with it. Logs, artifacts
and history stay. Copy anything you need from a failed run's checkout within
the hour.

SDK describe, plan, eval and attempt processes run from the acquired checkout
root. If describe fails before secret declarations are known, the diagnostic
names the error code and withholds the details because they may contain secrets.

## Remote execution

```bash
sparkwing pipeline trigger deploy --profile prod --detach -- --environment staging
sparkwing runs status --run RUN_ID --profile prod
sparkwing runs logs --run RUN_ID --profile prod --follow
```

The command prepares one sealed request and submits it to `POST /api/v1/runs`.
Detached output includes the stable run ID, team number and replay flag. Preparation
failures submit nothing.

`--ref` selects the execution commit. `--pipeline-ref` selects the pipeline
commit, subject to any configured source pin. That pipeline commit's
`package.json` determines Go versus TypeScript before source acquisition and
engine selection. A different SDK in the working tree or execution commit
cannot change the selection. A malformed selected manifest fails preparation.

The selected controller owns the run's records. Its intake derives the caller's
authority. A runner claims trigger and job units through one ordered queue. The
launcher creates Jobs for awarded plan, eval and work units. Both use the shared
matcher and hosts. Inline jobs stay with the run host.

The working-tree option submits an immutable source snapshot. Secret-shaped
files require explicit review through the allowed-file option. Keep credentials
in ignored files or outside the repository and inspect `git status` before
submission. Trigger and burst scan the final bundle for configured local secret
values before uploading it through the controller's signed storage binding.
The scan includes every object payload and the transported metadata, including
file names, commit and tag messages, refs, unchanged files and bundled history.

Here execution retains its one-time authority in an owner-only controller/run
record before hosting. Resume takes only the run selector and connection:

```bash
sparkwing pipeline trigger deploy --profile prod --runner here --reason repair
sparkwing pipeline trigger --resume RUN_ID --profile prod
```

The named claim supplies the original request and accepted plan. The first
interrupt asks the controller to cancel while the host keeps renewing and
draining. A second interrupt stops hosting and observation, then joins both.
Incomplete hosting or observation exits 3. See [here execution](hotfix-runner.md).

Hosting closes returned session resources before exiting, including when a
binding fails after allocating them. A cleanup failure remains an incomplete
handoff and preserves the binding or execution error.

CLI-hosted local and here execution use the earliest of the caller's deadline,
the award's binding deadline, the owner deadline and the parent capability's expiry.
Expired authority stops before host binding. Binding and hosting share that
context. The host receives a copy of the awarded runner identity, so binding
cannot change its labels.

### Team runners fetch source themselves

Source acquisition clones the sealed SHA directly from the authorized Git host.
An optional source bundle seeds acquisition. No cache mirror or package proxy
sits between the runner and origin. Source credentials require live claim
authority. A repository name alone grants no source access.

### What a laptop runner trusts

A runner executes accepted repository code as its OS user. Its private
credential file keeps accidental disclosure out of configuration and output.
Code running as that same user may still read it and other files in the account.
Use a dedicated OS account, container or VM and enroll only repositories whose
code may use that account's permissions.

Runner repository restrictions, granted reservations and resource capacity
filter claims before preferences order eligible work. Labels grant no pool
membership or repository permission. See [scheduling](scheduling.md),
[Git credentials](git-credentials.md) and the [threat model](threat-model.md).

### Pausing a registered machine

`sparkwing runners pause` stops the runner enrolled on this machine from claiming
new work, planning included. Jobs it already holds run to completion and report
normally. The runner keeps polling with no free slots, so it stays online.
`sparkwing runners resume` lets it claim again on its next poll, without a
restart. The pause survives a runner restart. For a runner enrolled with
`runners add --service-user`, pass the same `--service-user` to both commands.

The pause is local to the machine: a `paused` file beside the runner credential
in `runner.credentials_dir`. `sparkwing runners list` on this machine shows the
runner as `paused`. Other machines and the console see it as idle with no
claims. To stop the runner entirely, stop its service or run
`sparkwing runners delete`.

## Environment and secrets

A local run captures its environment once. Children retain its captured snapshot
when their invocation source becomes a child run. Submitted remote values use
separate encrypted storage. Children inherit the parent's environment source, and
schedules capture theirs at installation. The daemon's ambient environment never
replaces accepted values. The sealed spec records names and a digest. Values
remain in private host storage.

Shared process policy filters every spawn. Remote submission passes only the
minimal base, network/CA settings and explicitly allowed names. Credential-shaped
names remain excluded even when allowed. Proxy credentials are the passed and
masked exception. Capabilities, bootstrap values and protocol handles travel in
private files, memory, pipes or argv as specified by their contracts, never env.

Job startup settings are projected before process creation. Body and cleanup
receive the same complete attempt environment. A changed replan fails as
`plan_drift`. Secret arguments stay available to execution but are redacted from
previews, receipts and diagnostics. See [environment variables](environment-variables.md).

## Authorization model

Local and remote controllers enforce the same route policy. Team authority,
repository access, job bindings and claim liveness come from authenticated server
facts. A management credential cannot substitute for the current execution
holder. Public run details are redacted projections, not executable inputs.

An awarded host retains its selected controller transport for private execution
state, source credentials and storage. These controller API calls use the award's capability.
The runner's reusable claim credential stays with the claim loop.

The controller logs each HTTP server failure once with its request ID and masked
cause. Match the response’s `X-Request-Id` to the controller log to investigate a
generic client error.
Unmatched routes log the method and sanitized path with the 404 response.
The path excludes query parameters and masks registered secrets and credential
selectors.

### The laptop boundary

The local controller authenticates its OS account. Unix sockets require private
ownership and kernel peer credentials. Windows uses the account SID. An
unauthenticated or foreign peer is refused. The dashboard's TCP listener needs
a bearer session from a one-time link that `sparkwing dashboard open` mints over
the socket; no cookie is used. The link works once within 60 seconds, and the
browser then acts as the socket peer that minted it until 30 days pass since
sign-in, the session logs out, or the controller restarts. Idle time does not
expire a session. Sign-in and sign-out bodies are limited to 4 KiB. Dashboard
request headers and bodies, and browser sign-in and sign-out requests, have
15-second timeouts. Replacing a session does not wait for the old session
to sign out. There is no separate dashboard store. Root and
same-account code remain inside the machine trust boundary. See
[security](security.md#local-daemon-socket).

## Per-host concurrency

CPU admission waits appear as `job_admission_queued` run events with the blocking
reason, queue position and elapsed `wait_ms`. After the first event, changed
queue details are reported at most once every ten seconds during normal
operation. The live queue keeps the latest position and blocking reason.
`job_admission_granted` records the completed wait. Run status shows a claimed
job’s last recorded reason.

Admission arbitrates local CPU and memory. Concurrency groups coordinate declared
work through the controller. Neither is a credential boundary. Inline placement
keeps work on its run host without a reserved-label alias.

```bash
sparkwing queue list -o json
sparkwing queue priority --run RUN_ID --set front
sparkwing runs stats --sizing
```

Missing observations remain missing. They are never rendered as zero capacity.
An unavailable controller returns an error. See [admission](admission.md) and
[diagnosing admission](diagnosing-admission.md) for measurements and queue views.

### Capping sparkwing's share of the machine

Create the private machine file if it does not exist. These commands keep any
existing settings and set the required owner-only permissions:

```bash
config_dir="${XDG_CONFIG_HOME:-$HOME/.config}/sparkwing"
mkdir -p "$config_dir"
touch "$config_dir/config.yaml"
chmod 600 "$config_dir/config.yaml"
```

Edit that file and merge this block into it. If it already has an `admission`
section, change its `budget` key instead of adding a second section. Keep the
other settings. See [Permissions and writes](machine-config.md#permissions-and-writes).

```yaml
admission:
  budget: 50%,enforce
```

Admission charges against that host's capacity. `enforce` also asks the OS to
hold Sparkwing to the budget. On a systemd Linux host, the local runner's user
service starts with `CPUQuota` at the budget's cores, `MemoryMax` when the budget
names memory, and nice 10, so every job the runner hosts shares that cap. On
Linux, jobs the CLI hosts itself are niced as well. A runner without systemd,
macOS and Windows get no OS cap; macOS gives jobs background scheduling only.

[`Cores()` requests](admission.md#core-requests) reserve admission capacity and
are not per-job OS limits. Under `enforce`, a job can use more than its declared
cores while capacity is idle because all jobs share the runner-wide cap.

The controller reads the budget when it starts. After changing it, run
`sparkwing daemon restart`. The restarted controller replaces a runner started
under another budget; that runner finishes its held jobs under the old limits.
For an installed login service on the same CLI version, select
`sparkwing daemon restart --force`. On older CLIs whose on-demand restart returns
`restarted: false`, run `sparkwing daemon stop`, then start the next pipeline to
load the new budget.

`sparkwing queue list` reads the limits back from the running runner and reports
what the OS applied: `OS-enforced: runner jobs capped at 2.0 cores, nice 10`, or
`not enforced (<reason>); admission cap only` when a limit is missing, looser
than the budget, or no runner is running yet. If the service manager refuses a
limit, the runner still starts and the status says the budget is not enforced.
If the budget, the machine's size or a container limit cannot be read, no runner
starts and `sparkwing daemon status` gives the cause.
These limits cover the local runner only. An enrolled `sparkwing-runner` service
is not capped by them.
Runner labels control job placement, rather than an
OS resource sandbox. Operator ceilings refuse excessive author values instead
of silently clamping them. See [machine settings](machine-config.md).

## Windows with Git Bash

Native Windows is experimental and unsupported for production. WSL2 with
systemd enabled is the supported way to run Sparkwing on Windows. See
[known limitations](known-limitations.md#windows-is-experimental).

Experimental Go and TypeScript execution on native Windows needs Git Bash for
Bash and shell utilities. Pipelines also need native tools for the commands they
execute. Use `node.exe` to invoke JavaScript command entrypoints.

Windows process cleanup uses kill-on-close Job Objects. Unix uses owned process
sessions. Native Windows handle inheritance, cleanup and SDK execution
require Windows acceptance runs. Linux fixtures and cross-compilation do not establish
those behaviors. See [node protocol](node-protocol.md).


## Burst and overflow

### Direct Cloud routing

Route one invocation directly to Cloud without changing machine defaults:

```bash
sparkwing run test --route cloud --profile work
sparkwing run test --route cloud --profile work --detach -o json
sparkwing runs logs --profile work --run RUN_ID --follow
sparkwing runs status --profile work --run RUN_ID
```

`--route cloud` sends planning and jobs to Cloud through the existing
controller dispatch path. It works without a terminal and starts no local
execution controller. The CLI still captures and inspects the source locally.
Without `--detach`, it follows logs and returns the run's exit status.
Detached submission returns a receipt with `run_id` and `number` after intake.
`--run-handle-file PATH` also writes the run identity at intake.
Interrupting observation leaves the Cloud run active, as with `pipeline trigger`.
Use `sparkwing runs cancel --profile work --run RUN_ID` to cancel it.

Explicit Cloud routing never falls back to local compute, including on a
connection or upload failure. It selects Cloud immediately, without the machine
`prefer` holds or personal runners. Cloud credits and team admission limits apply.
The machine's burst `overflow_minutes` allowance applies to overflow, rather than
these directly selected Cloud jobs. `--profile` requires `--route cloud` or
`--route burst`. Omit it to use machine `run.routing.profile`. `--route local` selects local
execution for one invocation. Repository `run.route: local` still forbids Cloud.

Source-file approval, secret scanning, requester secret selection and masking
use the burst rules below. The upload refuses tracked files whose names or
contents look like credentials. The repository lists upload exceptions in
`.sparkwing/sparkwing.yaml` under `allow_secret_files`, a list of literal
repository-relative file paths. Cloud runs and `pipeline trigger --working-tree`
read the same list. The secret-value scan still applies, and an unmatched path
fails the run. For example:

```yaml
allow_secret_files:
  - fixtures/example.key
```

Requester values stay in controller memory. Direct
Cloud runs have no attached here host to resupply them after a controller restart.
If those values are lost, submit a new run. A working-tree run still reads only
team shared secrets, never repository pipeline secrets. `Inline()` does not return a job to the invoking machine.
Split work needing local credentials into
a local pipeline that invokes the remote checks and waits for their result.

### Machine overflow

Configure a Cloud connection and the preferences in machine `run.routing`, then
pass `--route burst` on each run that may leave this machine. A run without
`--route` stays local whatever the machine file says, so a script or hook shows
where its work can go. The machine file selects overflow preferences, local
secret sources, overflow limit and untracked source files. Repository configuration
can restrict execution to this machine and declare required secret names.

```yaml
run:
  routing:
    profile: work
    prefer:
      - target: here
        hold: 5s
      - target: machines
        hold: 10s
      - target: cloud
    local_secrets: [DEPLOY_TOKEN]
    source_files: [generated/fixture.json]
    overflow_minutes: 120
```

With `sparkwing run deploy --route burst`, the example gives this machine the first chance,
then the user's registered personal machines, then Cloud. Holds apply
while an eligible preferred claimant is live. An absent claimant does not delay
later capacity. Omit `prefer` to use `here` for five seconds, `machines` for five
seconds, then `cloud`. `name=NAME` selects a registered machine by name.
Named and pool selectors can narrow the requester's eligible personal machines.
Cloud executors require a `cloud` entry. Runners outside the sealed preference
set cannot claim burst jobs or read requester secrets, even after all holds expire.
Team runners remain excluded. The attached here owner retains its planning authority.

Repository restrictions apply to machine-authorized routing. For example, keep
deployment on this machine:

```yaml
pipelines:
  - name: deploy
    entrypoint: Deploy
    run:
      route: local
```

Cloud owns the run record. The invoking CLI hosts its scheduler, streams logs
and requests cancellation on Ctrl-C. The first interrupt keeps the owner alive
until local and remote jobs finish cancelling. Secret reads remain refused
during this drain. A second interrupt stops hosting.
Nodes use the existing claim, lease and
fencing rules. The local controller supplies this machine's admission only.
Before submitting a `--runner here` trigger, the CLI starts or waits for that
local controller, including when a profile selects a remote controller. Resuming
a here run also waits for local admission readiness before claiming it. If local
startup fails, a new trigger is refused before the remote run is allocated.
Other machines register as runners with Cloud. A shared runner on a person's
machine belongs under a dedicated OS user: see [shared runners](shared-runners.md).
Runner machines need `sparkwing-runner`
beside `sparkwing`, which `curl -fsSL https://sparkwing.dev/install.sh | sh -s -- --runner`
installs from the signed release. `sparkwing runners add --runner NAME
--personal --profile work` prints a code to approve on the controller's
`/device` page while signed in, and reserves the machine for that user's
asserted runs. Omit `--repos` for a personal runner. Repository scopes require
proven code, which personal machines never claim. With `--session-stdin` the
command reads an existing independent account session from stdin instead; the
session and its CSRF proof stay in memory, and after fetching the proof the
command attempts logout on enrollment success or failure. A token minted by
`sparkwing login` ends when its approving browser session signs out. If you
supply that same session for enrollment, a successful logout invalidates the
CLI token too. Copy the enrollment cookie from a separate private browser
window. Either way it saves only the new runner credential. A profile backed
only by a member token cannot enroll a personal machine without one of the two.
The team's `members_can_add_machines` setting defaults to true. Any member
can enroll a personal machine while it is on. When it is off, personal
enrollment requires team administration. Shared runners always require team
administration to enroll, mint tokens for or revoke.

Administrators change this setting in the console's team settings or with
`sparkwing team settings set --profile work --members-can-add-machines false`.
`sparkwing team settings show --profile work` reads it. Changes are audited.
Turning the setting off ends the personal machines that members without
administration enrolled, and turning it back on does not revive them: those
members enroll again. Administrators' own machines keep working.

A personal machine takes your own runs that select no runner, ranked under the
team's claim ranking. A run you trigger from this machine ranks it `here`. Runs
started by a push, pull request, release or schedule never reach it.

Machine-configured burst routing needs a foreground here host and refuses
`--detach`. Use `--route cloud` for a detached Cloud run.

Registered machines advertise labels and a configured concurrent-job count.
Required labels select eligible machines. CPU and memory observations are not
claim requirements. Enrollment can enable `local_admission` to share the
machine's local admission controller with local runs; claim authority and
placement still belong to the controller. With `local_admission` enabled, a
registered machine with no available local CPU or memory budget withdraws its
job capacity until budget becomes available. Planning continues while the
machine budget is full.

With `local_admission` enabled, the runner never starts the local controller and
must match its build. If no controller runs, or it runs a build the runner
cannot speak to, the runner claims no jobs, so runs wait for another eligible
machine or for the controller instead of failing. Planning continues. The
runner logs one `runner idle` warning per cause with the fix: `sparkwing
dashboard open` or `sparkwing daemon install` for a missing controller,
matching builds for a mismatch, or `local_admission: false` to stop sharing. It
logs `runner takes jobs again` once the controller answers. If the controller
cannot be read for another reason, the runner still claims and the job's own
admission decides.

Machine leases normally cover job execution and cleanup. On a local
controller, the CLI host or built-in runner on the private socket can
evaluate a job's `SkipIf` and check its memo before reservation only when the
machine is too full to grant the job immediately. For the built-in runner, this
unreserved work can include checkout, engine resolution, SDK installation,
and building the pipeline. Each execution process allows up to four early
checks for jobs with `SkipIf` and four for other memo jobs, with one of each
kind in preparation at a time. A job that cannot enter
the check or its preparation waits for normal admission.

A skip or a verified hit finishes without a machine reservation or queue entry.
Otherwise, the local run view shows a running attempt and its admission
wait detail. Its elapsed time includes that wait until the attempt ends. The
host then reports when the machine admitted the job, and the recorded attempt
starts at that time. The `job_started` event keeps the original time. If its
host dies and the award lapses during this wait, the store counts a
disruption. An unstarted award lapses without using a disruption.
After the grant, the host evaluates `SkipIf` and checks the memo again, then
runs the body and its cleanup under the lease. Source prepared for the early check is closed outside the lease.
Busy local work does not prevent jobs from becoming ready for overflow.
The store commits plan capacity with permission to release work. Each executing
host requests its complete job group set under its actual award before compute.
Scheduling holds no compute while logical admission waits. The requester takes a
provisional burst award unless its local ledger shows the job's whole CPU charge
certainly cannot fit. While it cannot, the here owner leaves the job ready for
Cloud or another eligible machine and checks this machine's local controller
again every 100 ms, without asking Sparkwing's controller. The wait does not hold
a `--workers` slot. If another executor takes or finishes the job, the owner
stops waiting after its next run snapshot read shows that. If the ledger cannot
be read within a second, or its answer is uncertain, normal admission decides
whether the job can start. After taking an award, the requester takes
logical admission, then tries compute without waiting.
If compute is unavailable, it returns the award and job reservations. The original
readiness ranking window survives, so other ranked claimants can take the job.
Ctrl-C cancels the wait. Concurrency slots count once even when a registered runner
shares this machine with the requesting CLI. Machine admission keeps Cloud run
identities separate from local records. Cloud overflow captures the working tree.
Use `pipeline trigger` for explicit committed revisions instead of `--ref` or
`--pipeline-ref`.

An unreachable controller before intake, including connection setup and source upload,
produces a message and a local run.
Authorization failures remain errors. After intake, a lost response or connection
cannot start a second local run because the admitted run keeps its Cloud owner.

The source bundle contains Git-tracked files with their working-tree edits and
deletions. Untracked files require their exact repository-relative paths in
machine `run.routing.source_files`. A repository `source_files` declaration
requires that machine approval, including for ignored paths. The bundle has
no parent history. Secret-shaped files are refused before upload. The local
secret scan checks every included object and source metadata, skips values shorter
than eight bytes and ignores PEM armor lines. Log masking keeps its full patterns.
Trigger and burst upload the private copy that passed the scan through authorized
content-addressed source storage.
Each executor prepares its private source workspace on first use and builds
the pipeline from the uploaded snapshot with its selected
engine. Go installation downloads the dependencies used by the pipeline.

Jobs publish declared artifacts through the same storage path on this machine,
on a personal runner and in Cloud. A dependent job's `Consumes` declaration
restores the producer's files into its workspace, including across machines.
A missing or corrupt artifact fails the consumer.

Declared dependency caches restore before the job and save successful cold
directories through its current storage authority. This applies here, on personal
machines and in Cloud. Package-manager cache paths use the persisted job
environment. Jobs share matching dependency caches within the same repository
and ref, while every write retains its originating job attempt for authorization.
Cache transfer failures warn and leave the next job to run cold.

Cloud allocates the CPU class selected by the team's price table and the
memory that comes with that class. This also covers jobs without explicit
resource settings. The allocation stays fixed for the award if prices change
or bootstrap authority is exchanged. Team standing and your overflow allowance
still control new Cloud admissions.

```yaml
pipelines:
  - name: test
    entrypoint: Test
    source_files: [generated/fixture.json]
```

Declare secrets in the pipeline, then authorize the names to resolve locally in
machine `run.routing.local_secrets`. Repository `run.local_secrets` lists names
only and cannot select requester sources or supply values. Machine secret
classification also remains in force for local snapshots. The CLI reads those names from its captured environment at
intake. Required missing values fail before submission. Other declared names
use the team's normal secret provider; a run of a local checkout or
working tree reads only its team's `--shared` secrets, never a repository's
pipeline secrets. Values travel outside the sealed request
and bundle, stay in controller memory, and are released only to the live
claiming process with masking enabled. The attached here host re-supplies values
on authenticated owner heartbeats and when it resumes after a controller restart.
Team deletion, terminal completion and owner lease expiry purge those values.
The Cloud chart supports one controller replica and uses a Recreate rollout.
Run intake, plan validation and secret release reach that same process.
Multiple controller replicas require an ephemeral secret relay or verified
run affinity before they can support requester-resolved secrets.
Retry also requires a fresh submission so values can be resolved again.

Local routing and offline fallback resolve the same configured names at intake.
Those environment entries are excluded from the saved local environment
snapshot. The local controller encrypts the resolved values in its store before
acknowledging intake, releases them only to authorized live hosts with masking,
and deletes them when the run becomes terminal. The values survive controller
restart. Retained backups can still contain their ciphertext. See
[local secret backups](backup-restore.md#local-restart-secrets-and-backups).

There is no per-user overflow cap by default. `overflow_minutes` narrows the
user's monthly Cloud allowance for this run. The account's saved limit can only
be tightened by the request. Read and change your saved allowance with:

```bash
sparkwing overflow show --profile work
sparkwing overflow set --profile work --minutes 120
sparkwing overflow set --profile work --minutes 0
sparkwing overflow set --profile work --uncapped
```

Zero prevents new Cloud overflow. `--uncapped` removes your saved cap.
Use `-o json` for the saved `monthly_minutes`, `used_seconds` and UTC
`period_start`. `GET /api/v1/overflow` reports `monthly_minutes`,
`used_seconds` and the UTC `period_start`. `PUT /api/v1/overflow` saves
`{"monthly_minutes":120}`, and `{"monthly_minutes":null}` removes the saved cap. These operations
use the selected account credential. Team standing tiers and the prepaid
balance still apply. Once the allowance is reached, new Cloud
claims wait while local and registered-machine capacity remains eligible.
Each lease renewal of running Cloud work reserves more time only while it fits
the allowance. A job the allowance cannot extend keeps the time it already
reserved, then is cancelled with the reason `monthly overflow allowance
reached`.
Deleting run history keeps its usage in the monthly total.

Published working-tree history retains its source classification without sending
the local checkout path. The controller imports history without executing it.

Each output upload in a local publication has 15 minutes, and so does the whole
publication of a detached run. During a foreground publication, a second Ctrl-C
abandons the upload and reports that the run stayed local-only. Publication
failure preserves the local execution verdict. Published history never replaces
the team's latest successful execution pin.

## Local controller reservation recovery

The local SQLite controller reconciles controller-dispatched runs after committed
writes and when work comes due. The maintenance tick still runs once a second.
The controller renews quiet reservations about every 30 seconds. Active
concurrency holders and waiters keep their one-second renewal cadence.
Shorter lease deadlines and unsettled work can require an earlier pass.

After a crash, an ungrouped reservation with a one-minute lease normally has
30 to 60 seconds left. Once it expires, the restarted controller reacquires
capacity through the ordinary admission rules.

In normal operation, a maintenance-loop stall of about 30 seconds can use up
the remaining time on an ungrouped one-minute lease. Before hourly storage
maintenance, the controller renews reservations to give that pass about a
minute. Job leases, funding, and cancellation can change the time available.

A run that cannot be reconciled, or a store error during maintenance, does not
stop the controller or its startup. The controller continues with the other
work, retries on the next tick and logs the failure in `wingd/d.log` at most
once a minute for each maintenance step. The controller still stops, or refuses
to start, when it cannot read which work is active.
