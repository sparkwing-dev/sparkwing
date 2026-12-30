# Local admission policy

Sparkwing's admission daemon decides when work may consume CPU and memory on one
machine. It does not assess job risk. Risk declarations and approvals remain
deterministic pipeline contracts and are unaffected by admission mode.

The store owns logical concurrency capacity in every execution mode. It commits
plan admission with permission to release work. An executing host requests its
complete job group set under its actual award, then acquires machine CPU and
memory. A queued set holds no partial grant. Every job needs a committed start
permit, including jobs without concurrency groups. The store decides and commits
admission skips, failures and queue timeouts; owners cannot assert those outcomes.

Claim selection leaves jobs unclaimed while their queue-policy groups are full.
Each search checks shared group accounting once, so a large blocked fan-out does
not delay an unrelated runnable job with repeated group probes.
A positive group `QueueTimeout` starts at the first eligible full-group check,
not at the eventual award. The store persists that start separately from queue
arrival order. Claim polling and reconciliation fail an expired wait with the
same `queue_timeout` reason and terminal event as awarded admission. An admitted
job retains its grant when replayed after that deadline.

An executable job evaluates `SkipIf` and memo first on its executing host, under
that permit. The coordinator acquires no job groups for evaluation. A job that
skips still waits for its slot, then settles skip and releases its groups. On a
full machine it can skip
[without a machine lease](#early-checks-on-a-full-machine). Approvals cannot
declare concurrency groups. Acceptance refuses them with an error pointing at the job after the approval. An approval's
`SkipIf` runs in a separate evaluation job before requesting approval, holding no
capacity. A true predicate settles as skipped through the same verdict owner.
The store never runs SDK code.

Recovery reconciles released work immediately. If plan capacity has lapsed,
running jobs finish and their results settle while the run waits to reacquire.
Only new ready, approval and expansion releases wait for that capacity. A live
waiter keeps its arrival order through owner handoff.

For a run that waited, was refused, or lost its daemon, see [Diagnosing admission](diagnosing-admission.md).

Commands that run or change work start the local controller on demand; read-only
commands do not. Private homes retire after 20 idle minutes
without live work or clients. The OS account's default home and installed login
services remain running while idle.
`sparkwing daemon stop` stops it. An installed systemd service or launchd agent
restarts it after failure. See [Local execution](local-execution.md).

Lease holders and queued runs retry with capped backoff for up to twelve minutes
after a connection breaks. A missing daemon host fails immediately, and a daemon
host that exits before serving gets at most three attempts. Each handshake can
wait a minute for an overloaded daemon. The replacement daemon keeps restored
leases for two minutes after it starts, so clients can reattach after a
restart. These waits require no admission setting. Before it applies a larger
budget or container limit, the replacement daemon cancels restored requests
whose process exited or whose run it confirms has ended, so the added capacity
goes to live work. That includes a run that storage retention deleted while the
daemon was stopped. It removes the queued requests of every such run in one
step, before releasing their leases, so capacity freed by one ended run never
goes to another. Periodic cleanup follows the same order for runs it
identifies as finished or cancelled.

The default mode is `auto`. To change the machine-wide
policy, set it in the `admission` section of `~/.config/sparkwing/config.yaml`
(see [Permissions and writes](machine-config.md#permissions-and-writes)
for creating an owner-only file and preserving existing settings) and restart the daemon.
`sparkwing queue` reports the active mode.

```yaml
admission:
  mode: auto # off, auto, or custom
```

The modes are:

- `off` does not gate CPU or memory. The daemon still owns run lifecycle,
  measurement and machine queue visibility. Store-owned concurrency groups still apply.
  Every local run executes as soon as it is prepared, however many there are.
- `auto` uses measured duration and resource profiles, weighted workload
  classes, bounded short-job backfill, and aging. It is the default.
- `custom` runs the deterministic scheduler with operator-selected weights,
  aging, and backfill-delay budgets.

Earlier releases had a `classic` mode. The controller and the CLI refuse a
`config.yaml` that still names it. Set `mode: auto` or delete the line.

## One home per machine

Admission is enforced per Sparkwing home, not per machine. Each home
(`SPARKWING_HOME`, or `~/.sparkwing` when unset) runs its own controller with
its own CPU and memory ledger, headroom and concurrency groups. Two homes on one
machine do not coordinate:

- Each controller counts the other's running jobs as external load and never
  sees its queued work.
- A job admitted while its own home holds nothing else is admitted even when
  the other home already uses the machine, so the machine can be oversubscribed.
- Concurrency groups of every scope, including `ScopeBox` groups and global
  groups such as a land queue, bound only the jobs of their own home.

Keep work that shares a machine in one home. A command run under another `HOME`
or `SPARKWING_HOME`, such as a temporary directory, starts a second controller
when it runs or changes work. Read-only commands never start one; with no
controller running they name the home they resolved.

## Workload classes

Classes express latency sensitivity without becoming absolute priority:
`critical`, `interactive`, `normal`, and `batch`. A run that a managed
pre-commit or pre-push hook starts is interactive. A run that a managed
post-commit hook starts is batch, and so is scheduled work. Other work is
normal, including a gate pipeline run by hand, and a retry keeps the class of
the run it retries. Sparkwing never infers critical work. When the operator's
allowed classes exclude a hook's class, its runs keep the ordinary default.
A pipeline can override the inference when it has a stable operational reason:

```go
plan.AdmissionClass(sparkwing.AdmissionInteractive)
```

Higher-weight classes are considered more frequently, while aging raises older
work until it overtakes newer arrivals. Between waiters of equal priority and
class score, the run that first requested capacity from this machine controller gets the
next available grant when both jobs fit. It keeps that order across job gaps and controller
restarts. Work from different originating controllers has distinct run identities.
On upgrade, live local runs and remote runs already holding or waiting for capacity use
their earliest surviving request. Local runs that have ended, including runs storage
retention deleted, get no order; their requests are withdrawn as on any restart. If the
controller cannot read which local runs are live, it stops without changing the stored
queue and upgrades on its next start. Previous versions did not record run order during
a gap between jobs.
Run duration and dependencies still determine finish order. Under `auto`, a
waiter becomes overdue after `priority_aging_after` newer requests. Overdue
waiters get first choice in job arrival order, subject to resource limits.

Admission class is resolved into the sealed execution options. Local run and
job admission consume that winner. Explicit request settings outrank pipeline
declarations, which outrank the inferred class.

Auto backfill uses measured p99 duration. A local job needs at least three
qualifying attempts to supply a duration, and custom policy can require more.
A short measured job may use capacity a blocked head has reserved while its
p99 fits within the head's remaining delay budget. Unknown-duration jobs never
pass a head that way.

## CPU burst lane

In auto mode, one local job at a time can start when CPU reservations are
full. The job must request at most one core before any machine-size clamp and
have at least three qualifying attempts with a p99 of at most 30 seconds. Any
workload class can qualify. Custom mode can set its own thresholds. Memory
limits still apply.

The local controller looks at up to 20 previous finished execution runs of the
same repository and pipeline in the machine's Sparkwing home. For the same job
ID, it counts successful attempts and attempts that ended because
`SkipIf` returned true. Each sample must be the job's only attempt, run locally,
and have a positive duration. The duration excludes any wait for the machine.
Memo hits and other kinds of skips are excluded.

Duration runs from the recorded attempt start to exit and includes in-attempt
setup. Within this window, the p99 is the longest qualifying attempt rounded up
to a whole millisecond. A long qualifying attempt can keep the job in the normal
queue until it ages out. A run that one host schedules reads the history once,
when it starts. In other runs each job reads it as it starts. Missing history or
an unavailable lookup also leaves the job in the normal queue.

A job that usually skips can enter the burst lane on short history and then
do long work. The lane is limited to one job at a time and defaults to at
most one extra core. The same short history can let such a job pass a
blocked queue head within that head's delay budget, whatever its core
request, until a long successful run enters the window.

## Early checks on a full machine

When a local job would have to wait for the machine, the host can first
evaluate its `SkipIf` predicates and then [check its
memo](caching.md#what-a-cache-hit-skips). A job that skips or reuses a result
finishes without a machine lease. A job whose predicate fails, for example by
panicking, fails there. Any other job joins the queue. After the grant, the
host evaluates `SkipIf` again and checks the memo again, and that answer
decides whether the body runs. An early skip is final, as it is on an idle
machine.

An execution process can run up to four early checks for jobs with `SkipIf` and
four for other memo jobs. Each kind prepares only one at a time, so a slow
predicate never delays the memo hit of a job without `SkipIf`. A job that finds
no free check waits for its lease before `SkipIf`. Metered and burst jobs get no
early check, nor do launcher and bootstrap awards or runners using an HTTP
controller connection.

Early checks hold no CPU reservation. Each predicate can run for its `SkipIf`
budget, 30 seconds by default. The check slots do not limit the CPU a
predicate uses, so keep predicates cheap.

## Queue order

Higher priority goes first. Waiters of equal priority follow
[class score and run order](#workload-classes). In `custom` mode with
`aging_every: 0`, they take positions in arrival order instead.
A run can [reorder its own jobs](#order-within-a-run) within those positions.
When the first waiter in the selected scheduling order does not fit,
a later, smaller waiter may start first only if the older one would still fit
beside it, and beside every job admitted after the older one, as soon as the
jobs admitted before the older one end. The check uses the CPU and memory the
machine offers now, after its reserve and [external load](#external-load),
so steady load from other programs cannot let a stream of small jobs keep a
large one waiting.
A waiter larger than that waits until the queue ahead of it drains; when no
Sparkwing work holds the machine, the oldest waiter starts even if it asks
for more than the machine offers.

## Order within a run

When jobs are waiting for a worker, a claim or machine capacity, Sparkwing
prefers the longest remaining path. With equal job durations, a compile
step that unlocks tests and packaging ranks ahead of independent checks
already waiting. A job that finds a free slot can start immediately.
Ranking never interrupts running jobs.

A job's rank is its expected duration plus the longest total duration of
any chain of unfinished jobs that depend on it. Ties keep arrival order.
Among independent jobs this can put a long job ahead of a quick check.

A local run owner asks its controller once for the timings of recent jobs.
For each job the controller averages successful first attempts that ran
locally without a retry. It looks at the 20 most recent finished executions
of the same pipeline in the same team and repository, by run number.
A job with no timing uses the median of every job measured in those runs,
including jobs this run does not have. That estimate
stays fixed for the run.

Without measurements, each job counts as one unit, so the longest chain
by job count wins. Remote owners use this rule too. The local owner waits
up to 500 ms for history and falls back to counting jobs if the read fails.

The run owner uses rank when handing out `--workers` slots and claims.
A waiting job can yield to 64 later arrivals plus the number of jobs ahead
when it joined. Once a job reaches that limit, the oldest such job goes first.

The machine queue reorders waiting jobs of the same run, owner, priority and
class when another job joins that group. Other runs keep their positions.
Their start times can still change if a larger or smaller job moves ahead
of them. Resource limits and concurrency groups still apply.

A job takes the [age](#workload-classes) of its new position. Overdue jobs
and jobs that have yielded 64 times keep their positions. A nonblocking
request never exchanges positions. In `sparkwing queue list -o json`,
`rank` gives the requested rank and `rank_yielded` counts how many times
a job gave up its position.

## Core requests

Each job is charged one core unless it declares otherwise. A job declares the
CPU it uses with `Cores`, down to a quarter core:

```go
sparkwing.Job(plan, "preconditions", &Check{}).Cores(0.25) // mostly git and network waits
sparkwing.Job(plan, "test", &Test{}).Cores(6)              // runs go test -p 6
```

```ts
plan.job("preconditions", async (ctx) => { await ctx.exec(["git", "fetch"]).run(); }).cores(0.25); // mostly git and network waits
plan.job("test", async (ctx) => { await ctx.exec(["npm", "test"]).run(); }).cores(6);
```

`Cores()` reserves admission capacity and is not an OS limit on the job.
When the machine budget ends in
[`enforce`](local-execution.md#capping-sparkwings-share-of-the-machine), which
caps the local runner on a systemd Linux host, jobs share that runner-wide cap,
so one job can use more than its declared cores while capacity is idle.

A small request lets a job that mostly waits start beside running work. A
larger request reserves more capacity in queue order, at the cost of fewer
jobs running at once; a job left at the default may run
more processes than it is charged, and the machine is then overcommitted, as
with fixed runner slots. A request larger than the machine
is charged the whole machine. Hosts without local admission ignore the request.
A host older than this setting does not name it in its handshake, so the SDK
leaves it out of the plan and the job keeps the one-core charge there.

## Memory requests

A job reserves no memory unless it asks. `MemoryGB` declares how much it needs,
in units of 1024^3 bytes:

```go
sparkwing.Job(plan, "e2e", &E2E{}).Cores(4).MemoryGB(8)
```

```ts
plan.job("e2e", async (ctx) => { await ctx.exec(["npm", "run", "e2e"]).run(); }).cores(4).memoryGB(8);
```

The job waits until that much memory is free after other programs, the machine
reserve and other reservations. If other programs leave too little, it starts once
no other job is running. Later jobs that do not ask for memory can start before
it, so it may wait long on a busy machine. The request is not a limit, so the job
may use more. Hosts without local admission ignore the request.

A job without a request does not wait for memory, however full it is. A runner you
enroll with local admission is the exception: it claims no jobs while no memory is
left to grant.

A host older than this setting refuses the plan and names `memory_bytes`.

## Labels and reservations

A job may use `Requires` with `Cores` and `MemoryGB`. A label chooses which machine
runs the job. `Cores` and `MemoryGB` choose how much of that machine to reserve, so
they matter only where jobs share one.

- **Sparkwing Cloud:** the size label sets the machine, its memory and the price.
  The machine runs one job, so reservations have no effect.
- **Your own machine:** a job that requires only a Cloud size label never runs
  here. With an alternative, such as `sparkwing-8cpu,gpu`, a runner labeled `gpu`
  may take it, and reservations apply if that runner uses local admission.

## Reported capacity

The queue and dashboard show ordinary grantable capacity from the reservation
ledger. The ledger caps applied host headroom at the configured budget, then
subtracts held reservations and floors the result at zero. External pressure
is a host observation shown alongside the ledger values.

Each committed grant or promotion records its own before and after availability
in the daemon journal. Grant records include the ledger sequence and admission
revision, so promotions saved together can be read in order.

## External load

Admission leaves room for other programs in the machine's reserve. CPU used
by other programs is drawn from the reserve first, and only the part beyond
it reduces what Sparkwing grants. On a 10-core machine with a 2-core reserve,
other programs using 0.7 cores leave 8 cores to grant, and other programs
using 3 cores leave 7. Once other programs use the whole reserve, Sparkwing
work and other programs together can fill the machine. Admission subtracts
external memory in addition to the memory reserve. A job's own memory stops
counting as external only up to what the job reserved, so an unused reservation
stays held and anything past it counts against the machine. In a container with a
cgroup v2 memory limit, file cache the kernel can drop (`inactive_file`) counts as
free. The queue view reports the reserve and the
whole measured external load side by side.

To keep some cores on offer however busy other programs are, set a
[minimum CPU share](machine-config.md#minimum-cpu-share).

Admission measures host busy CPU from cumulative kernel counters. Work by programs
that exit between readings still counts. The daemon also tracks the CPU of
commands registered to a job, from registration through exit. CPU used
by a job's own processes is never external: on Linux, Windows and macOS the
daemon follows the process tree of the host process that started the job and
counts all of that tree's CPU as Sparkwing load. Admission charges the job its
declared request, so a job charged one core that runs eight processes
overcommits the machine, as a fixed runner slot would; it does not shrink what
other jobs are granted. Where the daemon cannot read process CPU, all host
load counts as external.

## Custom policy

Custom fields tune the deterministic scheduler. This complete `config.yaml`
selects `custom` mode and sets every field to its `auto` default:

```yaml
admission:
  mode: custom
  custom:
    class_weight:
      critical: 12
      interactive: 8
      normal: 4
      batch: 0
    aging_every: 4
    priority_aging_after: 64
    backfill_delay:
      critical: 0s
      interactive: 2s
      normal: 10s
      batch: 30s
    interactive_burst:
      cores: 1
      max_p99: 30s
      min_samples: 3
```

When the file already has an `admission` section, put `mode: custom` and the
`custom` block inside that section. A second `admission` key makes the file
invalid. The scheduler reads `custom` values only when `mode` is `custom`.
The `off` and `auto` modes ignore them.

`aging_every` is the number of newer admissions that add one point to an older
waiter's class score. Zero disables class-weighted ordering.
`priority_aging_after` is the number of newer admissions after which a waiter
enters the overdue queue. Zero keeps priority strict. Omitted values keep
the `auto` defaults. The `interactive_burst` settings apply across workload
classes. Eligible work must have at least `min_samples` and fit within both
`cores` and `max_p99`. One job at a time may exceed CPU reservations by at most
`cores`, and memory limits still apply.

## Stress-testing admission

The manual `admission-stress` pipeline supplies repeatable synthetic workloads;
it is not part of `gate` or release checks. Its profiles pin the resource
dimension under test so each admission mode sees the same charge while the work
itself performs real sleeps, hashing, allocation, and page touching. The
CPU-heavy and light-sequential profiles intentionally leave memory unpinned so
host memory pressure cannot obscure a CPU admission experiment.
`light-sequential` pins its complete run so its roughly one-second end-to-end
duration becomes the learned admission unit:

```bash
sparkwing run admission-stress-light-sequential -- --class interactive
sparkwing run admission-stress-light-parallel -- --class normal
sparkwing run admission-stress-medium-fan-in -- --class batch
sparkwing run admission-stress-cpu-heavy -- --class batch
sparkwing run admission-stress-heavy -- --class batch
sparkwing run admission-stress # the complete phased matrix, class=batch
```

Each workload has a stable pipeline name so its measured history cannot be
mixed with a different shape. To exercise duration-aware contention, start one
or more `admission-stress-cpu-heavy` runs as batch work, then submit
`admission-stress-light-sequential` as interactive work. Use
`admission-stress-heavy` to verify that hard memory limits remain intact.
Repeat the same sequence after each admission-mode change and compare queue
decisions and elapsed time. The profiles are intentionally short and bounded:
each heavy node runs for four seconds with two CPU workers; the
combined-resource profile has three such nodes using 512 MiB each.
