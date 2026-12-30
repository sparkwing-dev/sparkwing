# Diagnosing admission

The daemon keeps a bounded JSON Lines journal in `<SPARKWING_HOME>/wingd/`, beside
`d.log`. Admission state lives in `<SPARKWING_HOME>/state.db`. The default home is the one Sparkwing reports in
`sparkwing daemon status`. The journal survives daemon exit and needs no runs
store. `events.jsonl` and its two numbered rotations retain at most 48 MiB.
On Unix, SIGUSR1 captures diagnostic stacks in `d.log.stacks`, capped at 2 MiB.
Each daemon start generates a fresh random diagnostic `incarnation`. `seq`
increases within a source and incarnation. Journal read errors are reported.

```sh
sparkwing daemon events --run RUN_ID -o json
sparkwing daemon events --since 30m --kind shutdown
sparkwing daemon events --run RUN_ID --explain
sparkwing daemon events --run RUN_ID --explain -o json
```

The command reads files directly, even when the daemon is down. `events` can
filter by run, elapsed duration, repeated or comma-separated kind, or incarnation.
It shows the newest 50 matching records by default. `--limit` accepts a positive
output count; increase it to include older matching records. Output keeps
chronological order.

JSON output is one event per line followed by a `kind: page` record whose
`truncated` field says whether older matching records were omitted. JSON is the
default when piped. Plain and pretty output warn on stderr when records are
omitted. With no retained journal, human output prints the directory it checked
and JSON emits an empty final page. Unreadable records are skipped, and their
count is printed on stderr. Records are ordered
by timestamp, incarnation, then sequence.

`--explain` renders a run's admission timeline in sentences, including descendant
job slot requests. Its JSON output
preserves all structured records without page metadata. It requires `--run` and
cannot be combined with list filters, or limits.

A retained record carries a timestamp, source,
incarnation, sequence, kind, run identity where known, and decision inputs in
snake_case `data` fields. Admission records carry the holder root PID, run ID
and pipeline where known.

`start`, `ready`, `drain_begin`, `drain_end` and `shutdown` describe lifecycle.
`request`, `queued`, `grant`, `denied`, `rejected`, `backfill`, `reprioritize`,
`contended` and `cancellation` describe admission decisions. `release` records capacity returning to the queue.
`headroom_sample` records capacity inputs. `dropped` counts records lost when
the bounded writer buffer filled.

Ticket state in `state.db` records committed cancellations and refusals. HTTP
connections and dropped polls hold no admission authority.

Journal writes do not hold admission. Policy endpoint URLs in records keep only
the scheme, host and path. Userinfo, query parameters and fragments are omitted.

## When AwaitChild is waiting for local cores

The local runner can report `Parent CPU reservation may be blocking AwaitChild`,
`Parent memory reservation` when the child waits for memory the parent holds, or
`Parent job` when the child asks for more than the machine can free while any job
runs, in the parent job's log and `<SPARKWING_HOME>/runners/*/runner.log`. The warning identifies the parent
job and child run and gives the observed reservation, request and available
amount. It appears at most once per parent SDK process when the awaited child's
job is queued for cores or memory. The wait continues.

Use `sparkwing queue list` to inspect current capacity. If the parent can finish
independently, call `StartChild` and let the parent finish so its cores become
available. If the parent needs the child's result, provide enough local CPU
capacity for both jobs.

## When several runs lose their leases together

Use `sparkwing runs logs --run RUN --events-only -o json` to find the recovery
event for each affected run or job, such as `run_requeued`, `job_requeued` or
`run_failed`. The event records when the controller changed that claim's
state. The lease may have expired earlier.

Read `sparkwing runs grep --run RUN --grep host_lease_keeper -o json` for
each affected run. Group records by keeper instance. Within each instance,
find the last successful `renewal_finish` and the next failed renewal, or a
`renewal_start` with no recorded finish. Compare those times with the runner
log. A missing finish can also mean the trace was incomplete. Check the
[sequence numbers and stream summary](observability.md#finding-a-run-and-its-logs).
When a run owner claims a job itself, its renewals can extend the job lease.
Check the OWNER records for that run as well as the NODE records for the job.

On Unix, capture both processes while renewals are still stalled. Send
`SIGUSR1` to the daemon and local runner for the affected Sparkwing home.
Each signal replaces the stack file beside the process log. Copy
`d.log.stacks` and `runner.log.stacks` to timestamped files before signaling
the processes again. Compare the heartbeat handler and the headroom sampler
in the daemon dump. If both are waiting for a database connection, look for
the goroutine already using the SQLite writer. The runner dump shows whether
a renewal is waiting for a response. A later snapshot can show whether the
same operation is still in progress.

## Queue views

```sh
sparkwing queue list -o json
sparkwing queue list --profile prod --group g:deploy -o pretty
sparkwing queue priority --run RUN_ID --set front
```

`queue list` reads one controller snapshot. A profile selects a remote
controller. Without a profile, the CLI starts the local controller on demand.
Bare `queue` shows help. Failed reads return nonzero with no success record on
stdout, so an unreachable controller cannot look like an empty queue.

The admission snapshot retains capacity, holders, run participants, ordered
waiters, pressure measurements and runner headroom. `--group` reads one
concurrency group, including its effective capacity, used cost, separate run
and job IDs, holder leases, supersession and waiter positions. JSON returns one
snapshot. Plain output uses tab-separated records. A value that holds a control
or text-direction character is printed as a Go double-quoted string.

`sparkwing runs status --run RUN_ID` gives every job that has not started one
reason in `status_detail`, from what holds it now:

| `status_detail` | What holds the job |
|---|---|
| `waiting for jobs it needs: ...` | Unfinished dependencies |
| `waiting for the run to release it` | Its dependencies finished and the run has not made it ready |
| `waiting for approval` | An approval |
| `waiting for a runner to pick up this run` | No runner owns the run |
| `waiting: requires runner labels ...` and other placement refusals | No eligible runner |
| `waiting for concurrency group capacity (... scope)` | A full concurrency group, before or after a runner claims the job |
| `waiting behind other jobs of this run, ...` | The run set `--workers`, and its owner has claimed that many jobs |
| `waiting for local CPU admission: ...` | The machine queue, with the blocking resource |
| `waiting for its scheduled start at ...` | A ready time in the future |
| `cancellation requested, waiting to be cancelled` | A cancellation that has not settled |
| `admitted by its machine, waiting to start` | The machine granted capacity and the job is starting |
| `unknown: ...` | A runner holds the job and nothing recorded says why it has not started, or a stored record could not be read |
| `ready, waiting to be claimed` | No other cause is recorded. It counts the run's jobs that are claimed and not started, which can hold it back |

A started job that is not executing shows `waiting to retry at ...`, `waiting
for child run ...` or `waiting for local CPU admission: ...`. A child started
with `StartChild` shows no wait, because the controller does not record when
the parent begins to await it.

A claimed job shows `unknown` until its machine queue or start is recorded, and a
run on a remote controller records no machine queue, so there it is common.

`waiting_since` is when the job became ready, or when a started job paused.
The wait counts from there across claims, not from the machine queue. After a
job starts, `waited_ms` is its whole time from ready to start. The `wait_ms` on
`job_admission_granted` covers only the machine queue. After a lost runner, the
wait starts again and leaves out the time the job executed.

A job that is not ready has a `waiting_since` only when its whole run waits: from
the run's creation or the loss of its runner, or from when it joined a full
concurrency group. That time is not in `waited_ms`. The start of `waiting for the
run to release it` is not recorded, so it shows no length.

The CLI and dashboard subtract `waiting_since` from their own clock, so a clock
that differs from the controller's shifts the wait they show.

When no job of a running run is executing, `runs status` and `runs list` say so
and name the job that has waited longest. The run's status stays `running`.

The group reason uses the check that claim selection uses: live usage, the
job's cost and whether an earlier runnable waiter has priority. A box-scoped
wait requires a known execution host. This reason can appear before the group
queue has a waiter record for the job, so use the group view for recorded queue
positions. When the run's execution deadline expires, the group reason clears
even if the job still appears pending.

`queue priority` changes local machine admission priority. It accepts an
integer, including zero, or `front`/`back`, resolved against the other runs in
the queue. It runs on the machine whose admission queue holds the run and
refuses `--profile`. The result preserves prior and new priorities and
positions. A holder keeps its existing lease. A missing run
returns a receipt and exits 1.

## Doctor reports

```sh
sparkwing doctor -o json
sparkwing doctor --timeout 15s -o pretty
sparkwing doctor --dry-run -o plain
```

Doctor inspects the project Go toolchain and repository hooks. Local
controller findings come through its lifecycle interface. Both modes use the
same diagnostic path. The CLI never opens `state.db`, repairs private-home
permissions or reaps processes during this command.

JSON output is one report. `controller_checked` is true only after the lifecycle
check completes. `findings` retains each finding's `code`, `message`, optional
`unit` and `hint`. When inspection fails, `controller_error` names the failure,
the report retains any completed findings, and the command exits nonzero.
Toolchain, hook-survey and install results remain in the same report. An empty
finding array with `controller_checked: false` does not establish controller
health.

The timeout bounds inspection and its subprocesses. It defaults to ten seconds
and accepts any positive duration. Cancellation keeps completed observations.

<!-- design:begin -->
Native runtime construction is not connected in this rewrite build. Doctor
reports machine observations and returns an unavailable controller error.
The machine hook survey uses the final machine reader. Lifecycle tests with
fakes cover the CLI composition. Native store-schema,
service-skew and removed-timer checks still require the runtime implementation.
Permission repair and process cleanup need controller-owned operations before
they can be exposed again. The retained sweep implementation keeps successful
cleanup results when an outcome-event write fails, including after run pruning.
Its report carries a `record_error` warning beside that session. Plain reports
count these as `unrecorded_step_outcomes`. A failed sweep still returns an error.
This does not connect process cleanup to the lifecycle CLI.
<!-- design:end -->


## Live job measurements

The local dashboard queue shows current, peak and average CPU cores and resident
memory separately from each job's reserved capacity. Averages cover measured
intervals since the controller began observing the job process. A controller
restart starts a fresh measurement history while admission tickets retain their
queue order and leases.

The host registers each job's process tree for measurement. Jobs sharing a runner
process remain unmeasured until their individual processes are registered. A
missing or reused job PID also remains unmeasured. Ending the job process does
not end admission until the host releases its lease, its holder process exits or
the host stops watching the lease.

A host watches each queued request and lease with an open controller request. If
none has been open for 60 seconds, the controller cancels the ticket with the
reason `its host stopped watching it` and returns the capacity. A job whose
registered processes are still running keeps its capacity until they exit. A host
suspended with Ctrl-Z or `kill -STOP` keeps its place, and the 60 seconds start
when it resumes.
