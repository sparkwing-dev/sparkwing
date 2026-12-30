# Observability

Sparkwing tracks run health, failure reasons, and resource usage so you
can debug failures fast and right-size containers.

## Finding a run and its logs

Use `sparkwing runs list --pipeline check --status failed --since 7d` to find
failed runs. Add `--profile NAME` to select a controller. Filters apply before
the page limit. JSON includes compact run records and a page record with
`next_cursor` and `truncated`. Pass the cursor with the same filters to continue.
Plain output prints run IDs, while quiet JSON prints an ID object per run.

`--by-pipeline` totals all matching pages. `--group-by job` groups failures in
the selected page by job, and `--group-by step` uses job/step identities.
Both failure views require `--status failed`. `--follow` emits newer matching
runs, including a run that fails after a later run has already failed.

Read a selected run with `sparkwing runs status --run RUN --steps`. Use
`sparkwing runs logs --run RUN --follow` for its logs, or add `--job JOB` for
one job. JSON preserves job attempts and trigger, plan or eval log subjects.
Log follow completes only after the controller reports final persisted logs.
Plain and pretty output show runner messages and attributes as text. Lifecycle
events show concise failure details, and retry events name the next attempt,
for example `job build retrying: attempt=2 reason=sdk_error`. JSON output
preserves the stored runner frames and event payloads. JSON printed by pipeline
code remains part of its message in every format.
An interrupted or incomplete observation exits 3, and polling again may
complete it. A run that does not exist, or that the credential cannot read,
exits 4: stop polling.

Native hosts also record structured `lease_keeper` diagnostics. Default CLI output, including JSON,
and the dashboard's human log rendering hide these records.
For a local foreground run, `sparkwing run PIPELINE --verbose -o json` includes
the stored diagnostics.
Use `sparkwing runs grep --run RUN --grep host_lease_keeper -o json` to read them
through the run's existing log permissions. No additional credential is granted.
The persisted host-owned `host_lease_keeper: true` stamp identifies these records
even when secret masking redacts the event name. The SDK protocol does not accept
this stamp; SDK messages cannot assign it.
Pretty prefixes keep physical log line numbers, so hidden diagnostic records can
leave gaps in those numbers. SDK protocol records using this reserved event kind
are renamed `sdk_lease_keeper` and stay visible as application records.
Diagnostic-only bytes do not start an upload timer. They ride the next real-output
cut or the final seal; the existing segment-size and total-byte bounds still apply.
Diagnostics only append to an already-bound stream, and no diagnostic opens a
writer. Each bound stream holds one observation window, which closes when the
stream detaches. The first window opens when diagnostics start, so records
captured before the first bind land in the first stream. Records already queued
for a stream drain into it before it seals. A retried job attempt binds a new
stream and opens the next window once the previous one has sealed. Keeper events
between two windows are not recorded. A stream that detaches before its window
opens gets no summary.

Each keeper instance records its OWNER or NODE role, unit generation, renewal
sequence, selected expiry and watcher reset, renewal-in-flight state and inherited
deadlines. A reset retains the originating renewal number even when a newer
renewal is in flight. All recorders in one process share the same monotonic origin.
Clock samples pair process-relative monotonic durations with wall time;
process birth and boot identity indicate whether process identity is complete.
On Linux, `origin_mono_before_ns` and `origin_mono_after_ns` bracket that shared
origin on `CLOCK_MONOTONIC`, the clock behind every `mono_*_ns` duration. A
sample's position on that clock is the bracket plus its duration.
`expires_mono_ns`, `deadline_mono_ns` and `execution_deadline_mono_ns` restate
the expiry and the inherited deadlines as offsets from the same origin. Each is
absent when its target has only a wall time, as an inherited deadline decoded
from a Cloud award does. The keeper holds a server-supplied expiry on the
monotonic clock and still enforces the server's wall expiry, stopping at
whichever comes first. It therefore stops no later than `expires_mono_ns`.
`expires_wall_bound: true` marks an expiry that came from the server, which a
forward wall-clock step, such as one after a host suspend, can end earlier. An
unmarked expiry is purely monotonic.
A failed renewal's `renewal_finish` carries `error_code`: the wire error code,
or `unclassified` when the error has none. It never carries the message. A
`cancel_requested` record, with `cancel_source` set to `renewal` or `wait`, is
captured before the keeper acts on a cancellation request. A complete window
without one saw no request.
The records contain no lease bearer or renewal payload.

Delivery is best effort and cannot delay renewal, expiry or stop. Capture never
waits for another capture: lock contention drops the record and increments loss.
At sealing, the host spends at most 100 ms of the existing retry-tail wait
draining the stream's queued diagnostics. It then writes one `kind: summary`
record per keeper instance. `summary.as_of_seal` marks a record that covers only
its window. `open_mono_before_ns`, `open_wall` and `open_mono_after_ns` record the
window's start, and `seal_mono_before_ns`, `seal_wall` and `seal_mono_after_ns`
record its cutoff. `last_delivered_sequence` is the last data sequence appended to
this stream. `captured` is the instance's last data sequence. `lost` totals the
instance's contention drops, queue overflows and delivery failures. A snapshot
that was captured and then lost counts in both. `drain_complete` is true only when
the window lost nothing. The summary repeats the last captured sequence and does
not consume one of its own.

A window's trace is complete when its stream has a host-stamped summary with
`drain_complete: true` and complete identity, and data sequences run without gaps
up to `captured`. The claim ends at the cutoff. The keeper keeps renewing through
the finish write, and later events fall outside the claim. `execution_end` does
not mark the final sequence and may fall after the cutoff. A missing summary
means incomplete diagnostics. That happens when the drain budget expires or the
summary write fails. Neither condition changes the run outcome or the log
lifecycle.

A zero inherited deadline does not imply that a lease watcher has no expiry. Log
closure or lost writer authority can discard a tail; diagnostics do not extend log
authority or execution lifetime. These records share the run's existing log
storage limits, retention and upload policy.

Search several runs with `sparkwing runs grep --grep PATTERN --pipeline check`.
Search output retains its continuation even when a page has no matching lines.
Each log read or search request scans at most 256 MiB of log bytes for at most
10 seconds, and a run selection is capped at 1000 runs. A scan that reaches a
bound returns a truncated page with a continuation that resumes where it stopped.
Use `--quiet -o plain` for matching run IDs. Annotation and approval commands
under `runs` use the same selected controller and preserve structured failures.

The rewrite's CLI adapters are implemented against the shared controller
contract. Final server read adapters, annotation policy and persisted log
completion remain integration requirements.

A job that has not started shows what it waits for in `status_detail`. See
[queue views](diagnosing-admission.md#queue-views) for each reason and how the wait
is counted.

Jobs that never started still show their terminal explanation in `status_detail`.
An upstream failure names the dependency that blocked the job. A queue deadline
shows `queue_timeout: timed out waiting to start` even when no execution attempt
exists.

When a failed job records no reason of its own, plain and pretty `sparkwing runs
status` show the reason recorded on its final attempt in the `DETAIL` column. A job
that fails at the cap of three disruptions shows `agent_lost` this way.
The column stays empty unless the complete attempt history ties that attempt to the
job's final attempt number and claim generation. The reason is reported data,
because a job's own code can report any reason. JSON output leaves the job's
`status_detail` empty and keeps the reason under `attempts`.

Local daemon readiness reports whether its controller has opened and reconciled.
A busy database writer does not make a readiness probe wait. Status requests
still read committed database state and report database errors.

Idle claim polls refused for arriving before the suggested interval log at debug.
Their HTTP 429 response, `Retry-After` advice and `sparkwing_principal_throttled_total`
counter remain available. Request-budget violations log at warn.
Queued card refund submissions with `succeeded` or `pending` status log at info.
Failed or canceled refund submissions and declined refills retain warning logs.
Checkout service failures log at error.

HTTP failures caused by a canceled client request log at info. Before response
headers are sent, these failures return HTTP 499 (Client Closed Request).
The request's status and audit records remain available. A database driver's
`bad connection` error on a canceled request also follows this rule, because pgx
can replace a cancellation error with that sentinel before sending SQL. The same
connection error on a live request remains HTTP 500 and logs at error.
A canceled request does not lower
the log level of an unrelated server fault, which still logs at error. Rollback
cleanup failures caused by closed connections or canceled contexts log at debug.
Other rollback cleanup failures log at warn.

## Admission wait progress

Live human output from `sparkwing run` and `sparkwing runs logs --follow` shows the
machine's running holders and their charges, then your queue position. The next
waiter reads `you are next`. Deeper waiters show `position N of M`.
The line includes requested capacity and its source, free and held capacity,
the reserve, external load, and expected clear time when measured durations
support an estimate. These numbers come from the same queue snapshot as the
dashboard capacity panel.

After queue entry, progress checks at intervals of 30 seconds, 1 minute,
2 minutes, then 5 minutes. It prints only when holders change, your position
moves, or the blocking resource changes. Availability readings and ETA countdowns
alone produce no output. If the queue snapshot is unavailable, the persisted
wait reason appears once. JSON and filtered log reads retain their event records.

## Run statistics and sizing

`sparkwing runs stats --pipeline check --since 7d` reads every matching root-run
page. JSON contains separate successful, failed, cancelled and active counts.
Success percentage counts terminal runs, including cancellations. Mean duration
and nearest-rank P50 and P95 use runs with both timestamps. Plain output emits
pipeline names. A failed page read produces no partial totals.

`sparkwing runs stats --sizing` reads `GET /api/v1/sizing`, the same answer the
dashboard's Capacity page draws. Each pipeline carries:

- `charge`: the CPU and memory estimate the controller resolves, with its
  `source`. `measured` needs three runs; `default` is half the machine's cores.
- `rollup`: duration, CPU and memory distributions of whole runs. It is `null`
  until a run whose only job, not counting memoized ones, succeeds on its first
  attempt with samples. The samples of several jobs do not show what they used at
  the same moment.
- `jobs`: the same distributions for each measured job.

A zero is a measured zero. A pipeline or job without measurements has a `null`
rollup or no row, and the table prints `-`. A memoized job did no work, so it adds
no measurement and does not lower a learned size; it is not counted. Sizing keys on
the pipeline name, so pipelines that share a name in different repositories share
one record.

JSON emits one record per pipeline and plain output emits pipeline names. Only a
machine's local controller learns sizing; any other refuses with
`capability_unsupported`.

Sizing reset selects `--reset --pipeline NAME` or
`--reset --all-pipelines --yes`.
Its HTTP adapter returns `policy_missing` because the route contract has no
authorized reset operation. It changes no state.

## Incomplete logs

Each job attempt has a 64 MiB cap on uncompressed log records, including JSON
metadata. At the cap, the runner appends
`[sparkwing] truncated: the node log reached its 64 MiB cap` and discards later
output. Paged reads report `logs truncated: the node log reached its 64 MiB cap`
as an error, including when a filter excludes the stored marker.

Log storage runs independently of plan acceptance, expansion acceptance, run
completion and node reporting. Those commits never wait for log uploads or closure.
Flush effort is bounded by the existing one-minute log tail window. Cloud job
cleanup waits for the current attempt's final seal within that window. Existing
execution and credential deadlines still apply. Log I/O holds no lock shared
across jobs. Log subjects use the committed attempt, without
logging-only principal refreshes or node lookups. The store creates each stream
in the transaction that starts its attempt or grants its owner log-writing authority.
Direct owner claims register at award; Cloud owner claims register when the runner
exchanges its bootstrap credential. A bootstrap award that is released or expires
before exchange has no log stream because it cannot write logs. Once exchanged,
an owner stream requires a final seal even if it produced no bytes. Hosts open
spools without a registration request. Hosts also seal streams that produced no
bytes, so quiet units do not keep log follow waiting after completion. Completed
trigger, plan and eval claims can seal their own stream during the same tail window.
If a retry refuses the prior attempt's
detached flush, that stream stays visible in run details and maintenance seals it
incomplete.
The host emits a `"run logs incomplete"` operator error with the run identity,
node when known, and
a masked error. A failed stream is recorded as incomplete. When publishing a
stream's final manifest fails for any reason, the host asks the controller to
seal the stream incomplete and keep the segments already recorded. The stored
reason is `upload failed`; the full error stays in the operator log. If that
seal also fails, log maintenance seals the stream incomplete after the writer
ends. If the controller cannot be reached, the host reports the loss in its
operator log and makes a bounded attempt to record the incomplete stream.

Secret masking and required output verification still govern execution. A log
outage does not relax either check.

## Observational state-write failures

The node log emits a `state_write_failed` warning when a step lifecycle,
annotation, or summary cannot be written to the state backend. The record names
the node and, for step-scoped records, the step, with `run_id`, `operation`, and
a bounded, secret-masked `error` in its attributes. Inspect these warnings when
stored state disagrees with the execution log.

The original event and work outcome remain unchanged because these records
observe execution rather than govern it. The warning does not repair the
missing state. It uses the underlying log path, so loss of that log path can
also prevent delivery of this diagnostic.

## Lifecycle events

The store writes job lifecycle events in the transaction that changes the job.
Application retries retain their claim and advance the attempt ordinal.
Lease-lapse recovery records a separate disruption. Hosts do not emit a second
terminal event after reporting a result.

| Event | Meaning |
| --- | --- |
| `job_started` | The awarded job began an execution attempt. |
| `job_retrying` | An application failure started the next attempt under the same claim. Its `attempt` names that next execution ordinal. |
| `job_requeued` | A claim ended before the job did. `cause` is `lease_lapse` when the runner stopped renewing it, or `release` when the runner handed it back. |
| `job_succeeded`, `job_failed`, `job_cancelled` | A terminal execution result committed. |
| `job_skipped`, `job_superseded`, `job_memoized` | A scheduling or reuse decision committed. |

When a lease lapses, `job_requeued` or the terminal event also carries
`last_heard_at`, the last time the runner claimed the job or renewed its lease.
The runner may have done more after that, such as start the job.

Exact replay creates no second event. Native host and controller integration
must preserve these store decisions.

A funding refusal or hold records a metered job cancellation naming the balance
shortfall or hold and its remedy. The owner and keeper stop when they receive
it. Its lease cannot renew past the funded horizon or the durable drain
deadline. Add funds, enable automatic refill or resolve the named hold before
re-running the cancelled work.

## Failure reasons

A failed node carries a `failure_reason` when the controller could
classify the failure. The classification is automatic, so the common
infrastructure failures are named rather than left for you to find in
the logs.

| Reason | What happened | What to do |
|---|---|---|
| `oom_killed` | Container exceeded its memory limit and was killed by the kernel (exit 137). | Raise the runner memory limit or reduce the pipeline's memory use; check the resource chart. |
| `timeout` | Node exceeded its configured execution timeout. | Raise the timeout or optimize the pipeline. |
| `no_progress_timeout` | Node emitted no observable progress for its configured inactivity window. | Check where the node stopped, stream command output or report progress when work is healthy, and raise the inactivity window if the expected quiet period is longer. |
| `agent_lost` | The runner holding the job's claim stopped renewing it. Started work requeues in the same run until three disruptions have occurred. | Check the runner and `job_requeued` events. Pretty `runs status` lists each attempt's recorded reason and whether the next attempt ran on the same claim or a new one. Recovery preserves the application retry budget. |
| `queue_timeout` | Either a node waited past its concurrency group's `OnLimit: Queue` timeout without getting a slot, or no agent claimed the node within its claim wait (default 24h; the error starts `unclaimable:` and names why). Status preserves `queue_timeout` and an explanation even if the job never started. | For a concurrency wait, raise the group's capacity or its queue timeout. For an unclaimed node, ensure runners are up and their advertised `--label` set satisfies the pipeline's `requires:` / node `.Requires()`. |
| `credits_exhausted` | The team's prepaid balance or a funding hold refused the next execution slice, and the job stopped within its drain deadline. | Add credits or resolve the funding hold, then start the run again. |
| `unpriced_cpu_class` | The node asks for more cpu than the largest class the credit rate table prices, so no claim can be billed. | A Sparkwing Cloud operator can add the class to the credit rate table. Otherwise lower the node's cpu request, then re-run. The terminal job event records the `unpriced_cpu_class` reason. |
| `job_duration_limit` | A Sparkwing Cloud job reached its team's standing maximum job duration, counted from its first Cloud award, before an award could start it; the error starts `job never started` and names the limit. | Run it again. If Cloud jobs keep waiting for capacity, contact support@sparkwing.dev with the run ID. |
| `runner_lease_expired` | The worker that claimed this run's *trigger* stopped renewing its lease. The controller returns the trigger to the pending queue and cascade-fails every node the run had not finished. | Check the worker that claimed the trigger. The trigger is re-claimable; this run is terminal. |
| `verify` | The node's action completed, but its `Verify` postcondition returned an error -- the failure is at the verify stage, not the action. | Inspect the `Verify` assertion and the action's actual output. |
| `source_unavailable` | A launcher Job's init container was refused the run's source credential. The refusal answers the same on every attempt, so the node is not retried. | Check the source credential the controller holds for the repository, then re-run. |
| `source_fetch` | A launcher Job's init container could not check out the run's source for a reason a later attempt may not meet. The node is retried within its budget, a planning node included. | If every attempt fails, check that the repository and commit are reachable from the cluster. |
| `expansion_failed` | A generator job finished but its generated jobs were never added, for example because evaluation could not fetch the source. The generator keeps its `success` outcome; status shows this reason on it and its error as `expansion failed: <masked error>`, and jobs waiting on the generated group name it as `(expansion failed)`. | Read the error in `sparkwing runs status --run <id>`, fix its cause, then re-run. |

A plain pipeline-level failure (a failed test or command) carries no
structured `failure_reason` -- read the logs.

A log write the controller rejects, or a log store that stays unreachable,
never fails the run or changes a job's result. The job keeps its real
outcome, the runner seals that attempt's log as incomplete, and it records a
`"run logs incomplete"` error in its own log for the operator. Readers see the
gap: the log ends with `[logs incomplete: <reason>]`, a live stream ends with a
`log_incomplete` event, and a log the runner never sealed reads as incomplete
a minute after its attempt finished.

### How detection works

The Kubernetes runner polls its Job while the node runs, surfacing the
pod phase (including `ImagePullBackOff` and friends) as a status detail.
When the Job reaches a terminal condition and the pod did not write its
own terminal node row, the runner inspects the pod's terminated
containers: an `OOMKilled` container records `oom_killed` with the
container's exit code (137 when the API reports none), and any other
non-zero exit records the exit code with no structured reason. Either
way the node fails as soon as the Job terminates rather than waiting for
the heartbeat sweep.

For nodes where the pod disappears entirely (node failure, eviction),
the controller's heartbeat sweep catches the missed lease and marks the
node `agent_lost`.

A runner records `execution_attempts` on the node, and so does the
local orchestrator for a node it runs itself: those entries carry executor kind
`local`, location `local`, and the host name as the executor. Each entry has
the global attempt ordinal, source or retry run, executor
name and kind, controller-owned location, timestamps, outcome, failure reason,
and retry link. Missing legacy attribution remains unknown. Node read responses
omit claim generations and all coordinator,
membership, holder, token, reservation, and internal executor identifiers.
Public event reads also omit claim generations from attempt-lifecycle
payloads.

The store records `job_started`, `job_retrying`, `job_requeued` and terminal job
events in each transition's transaction. Owner recovery records `run_requeued`.
A started lease lapse closes the attempt with `agent_lost` and consumes one
disruption within the same run. An unstarted lapse consumes none. These payloads
carry attribution, not credentials.

Remote logs use immutable substreams keyed by claim generation and execution
attempt. A stale append is rejected, while an append that had already passed
validation before lease loss can finish only in the old attempt's history. The
normal log read and stream merge those substreams; exact reads may select
`attempt` with `claim_generation`, `attempt` with `trigger_generation` for
trigger-owned node work, or `trigger_generation` alone for `_compile` output.

### API

`GET /api/v1/runs/{run}` returns a safe public run view with `jobs`,
`attempts`, optional `steps` and tagged log subjects. Job detail uses
`GET /api/v1/runs/{run}/jobs/{job}`. Display fields include status, outcome,
state sequence, generation, attempt and timestamps. Raw declarations and
execution credentials are excluded.

Recovery reads the persisted masked failure through
`GET /api/v1/runs/{run}/jobs/{job}/failure` with `source_generation` and the
authorized recovery read edge. A status string cannot substitute for that
record. The failure contains its canonical error, job and stage.

Fetch logs separately with `sparkwing runs logs --run RUN`.

Controller log reads use the same configured object backend as signed uploads.
Each read rechecks the authenticated actor and its holder/generation before
fetching committed bytes. Log streams return `Cache-Control: no-store`.

## Log completeness

A log cursor belongs to one run, job and filter selection. If a read refuses
it as a mismatch, remove `--cursor` (the HTTP `cursor` parameter) to restart
the selection, or reuse a returned cursor with the same run, job and filters.

A log page contains `records`, `next_cursor`, `truncated` and `complete`.
An incomplete page retains a cursor even when it has no records. A truncated
page requires another read immediately. Follow polls only after reaching a
nontruncated incomplete page. Completion requires both persisted terminal state
and final log segments. If a terminal run still has unsealed logs after the
one-minute final-tail window, observation drains the committed records and reports
incomplete logs instead of polling forever.

Without `--follow`, `sparkwing runs logs` drains all available pages, then exits
3 with `logs incomplete` if final log segments are still pending. A successful
job can still have uploads in flight. Use `--follow` to wait for the final logs.

Each output record names exactly one tagged subject. Job-attempt subjects retain
team, run, job, generation and positive attempt ordinal. Trigger, plan and eval
logs use owner-unit subjects with their own generation. Eval logs also name the
terminal source job and source generation. They never invent a job or attempt
for work that ran before one existed.

Lifecycle event records carry their event kind and optional job/step attribution
separately from output subjects. The cursor retains every selected subject,
including descendant runs when a tree read is requested.

### Node logs kept as segments

The log contract cuts masked segments at the shared size or interval, flushes
on completion and records a manifest. Signing uses
`POST /api/v1/claims/{claim}/log-segments` under the current tagged subject and
claim fence. Each request names one segment or the final manifest with its
exact stored size and SHA-256, and the signed PUT accepts only those bytes. The
controller selects retention class and storage keys. Segment PUT URLs grant no
read authority.

Reads through `GET /api/v1/runs/{run}/logs` and
`GET /api/v1/runs/{run}/jobs/{job}/logs` reauthorize each page. Live ring gaps
fall back to persisted segments. Log reads remain controller-proxied and exempt
from the team's daily data-download cap. Retention classes expire independently
of the newest-successful run pin.

Native log signing, cursor persistence, segment fallback and final completeness
still need integration evidence. An incomplete follow returns exit 3 even if a
separate status read already sees success.

## Failure excerpts

A node that fails while running a command records a bounded excerpt of
that command's output -- the last 20 lines, at most 4 KiB, with resolved
secret values redacted. The node's `error` carries it as text, led by
the failure headline and, when output was dropped, a marker naming the
`sparkwing runs logs` command that prints the whole thing.

`sparkwing runs status --view errors -o json` and `sparkwing runs status -o json` also
carry the excerpt as structured fields, so a consumer does not have to
parse the error string:

```json
{
  "node": "build",
  "outcome": "failed",
  "error": "build: command failed (exit 2): go build ./...\n… earlier output omitted (see: sparkwing runs logs --run run-... --job build)\npkg/thing/file_300.go:12: undefined: Helper\nFAIL",
  "log_excerpt": "pkg/thing/file_300.go:12: undefined: Helper\nFAIL",
  "log_excerpt_truncated": true
}
```

`log_excerpt` is the raw excerpt without the headline or marker;
`log_excerpt_truncated` reports whether output was dropped. Both fields
are **absent together** when there is nothing to excerpt -- a node that
failed with a plain error rather than a command, and any node that did
not fail on its own (a cancelled or upstream-failed node never gets an
excerpt, and nothing reads its logs to invent one). The failure itself
is always reported; only the excerpt can be missing.

A job that fails before it starts -- a pipeline that does not compile, or
source that cannot be fetched -- has no attempt and so no logs. Its masked
error, which carries the compiler output bounded to 8 KiB (its first line
and its end), is the job's `error` in `sparkwing runs status` (every format,
including `--view errors`) and in the console. `sparkwing runs logs` prints
it after the run's logs with a note that the job failed before it started
(a `job_failed_before_start` record with `-o json`).

A run whose pipeline fails to plan -- it does not compile on the host, or
its `Plan` returns an error -- has no jobs, so it has no job logs either.
The plan host records the same masked, bounded error on the run: it is the
run detail's `failure`, which `sparkwing runs status` prints as `run error`
(and `--view errors` as a `run` row), and `sparkwing runs logs` prints after
the logs (a `run_error` record with `-o json`). The console's run page shows
it under "No DAG for this run". All three add a hint to check the
pipeline locally with `sparkwing pipeline plan --pipeline <name>`, though a
failure that depends on the host, such as one behind a build tag, may not
reproduce there. With `-o json` the hint is the `hint` field beside the
failure: on the run detail, the `--view errors` run row and the `run_error`
record.

Excerpts travel as a `node_failure_excerpt` run event, so they read back
identically from a local run store and from a controller.

### When an excerpt cannot be read

Absence normally means "this node published no excerpt". Where that
cannot be established, the failed node carries
`"log_excerpt_unavailable": true` instead, and never a fabricated
excerpt. Two cases produce it:

- **A run with more than ~50,000 events.** The lookup scans the run's
  event stream and stops after 50 pages of 1,000. It also stops as soon
  as every failed node has its excerpt, so only a run that is both
  enormous and failing late is affected.
- **An event stream that cannot be read** -- a controller that is down
  or rejects the request.

One case reports plain absence even though an excerpt might have
existed: a run **mirrored to S3-backed state** (`DumpRunState`) carries
its runs and nodes but no events, so a mirrored run reads back with no
excerpts at all. The node's `error` still carries the excerpt as text.

## Resource usage metrics

Only jobs run by the local controller on this machine record CPU and memory
samples. The run's host stores one `interval` sample every five seconds and one
when the job finishes. Each is the local daemon's latest reading of the job's
processes, which the daemon also takes every five seconds. A job that ends
before the daemon has measured it stores no sample, so its page is empty and it
adds nothing to learned sizing. A learned duration runs from a job's first
sample to its last, so it can be about five seconds short, and is zero for a job
with one sample. A `SkipIf` predicate that runs under the job's lease is sampled
as part of the job.

A sample can undercount CPU, and nothing in it shows when it has:

- Every platform counts only processes alive at a reading, so a short command
  between two readings is missed.
- Linux needs the same process in two readings to give it a CPU rate, so a
  process that lives less than about five seconds can add no CPU.
- macOS reports each process's CPU as a decaying average, so a new process reads
  low for its first second or so and a burst fades instead of ending at once.
- Windows leaves out commands that the host runs for the job.
- Work in a container that the job starts, such as `docker build`, runs outside
  the job's processes and is not counted.

A job made of many short processes, such as a compile, can therefore teach a
profile fewer cores than it used. Pin the cores of such a job instead of relying
on its learned size.

Sampling never fails a job. A sample that cannot be delivered within five
seconds is dropped. If more than one in a hundred is lost, the host adds a
`partial` point when the job finishes. A controller that stops answering can
delay the end of a job by at most two seconds. If that point is lost as well,
the stored samples do not show the loss.

Enrolled `sparkwing-runner` machines, Kubernetes runners and Cloud runners do
not record samples. A completed Cloud job with no stored samples returns HTTP
503, code `unavailable`, with `metrics unavailable on Cloud runners`. A
completed job on the other runners returns an empty page, and so can a pending
or running job. Samples stored by earlier runtimes remain readable.

Billing uses claim duration and class rates rather than resource samples.
Resource metrics and billing usage are separate records.

Each stored point has a `kind`:

- `interval`: a sampled CPU rate and memory reading, including measured zero.
- `command`: a completed command's lifetime CPU and memory report, including
  commands whose reported CPU time is zero.
- `partial`: a marker with no reading. More than one sample in a hundred was
  lost, so this job can raise a learned profile but not lower it.
- Empty or omitted: unknown measurement kind. These points remain readable,
  but a node's unknown points prevent its observations and the run rollup
  from updating learned profiles.

Only interval rates contribute to sampled CPU peaks and percentiles.
A command's lifetime CPU cannot be assigned to its completion interval.
Command memory contributes the largest command peak in a window; this does
not establish the combined memory of overlapping children. These limits
must be considered before using learned costs to reduce resource pins.

### API

`GET /api/v1/runs/{run}/jobs/{job}/metrics` (see
[api-reference.md](api-reference.md)) returns the sample points:

```json
{
  "points": [
    { "kind": "interval", "ts": "2026-04-12T10:00:00Z", "cpu_millicores": 450, "memory_bytes": 536870912 },
    { "kind": "interval", "ts": "2026-04-12T10:00:05Z", "cpu_millicores": 1200, "memory_bytes": 1073741824 }
  ]
}
```

### Using metrics to right-size containers

Containers record no samples. Use samples from local runs of the same jobs.

1. Run representative workloads, including overlapping work and retries.
2. Open the run detail in the dashboard and expand **Resources**.
3. Compare measured usage with configured requests and limits. Investigate
   memory pressure and CPU throttling where usage approaches a limit.
4. Before reducing requests or limits, verify measurement coverage and leave
   headroom for workload variation and peaks between samples.

## Dashboard

Runs lists show the intake-sealed trust class (`verified-default`, `verified`,
`actions`, `schedule` or `asserted`). A run naming `main` remains `asserted`
unless intake verified its provenance. The Start a run toolbar wraps on phone
screens so its controls remain reachable.

When a run-list, run-detail or run-submission request encounters a server error,
the console shows retry guidance, the configured support contact (falling back
to support@sparkwing.dev), and the response's request ID when present. It hides
the backend error body.

The dashboard shows failure information where a run's detail is:

- **Runs page**: a failure-reason badge on each failed node, both in the
  node list and in the selected-node panel, with the exit code when one
  was recorded.
- **Resources**: a collapsible CPU/memory view per node on the run detail. It
  separates the admission reservation, interval samples, exact process totals,
  and command totals instead of treating them as one measurement. A cached node
  says that its body did not execute. Exact totals remain visible for short
  nodes that finish before a second sampler tick. The samples refresh while the
  node is running.

It also shows what admission is doing with the machine:

- **Queue page**: the live admission queue -- every resource with its
  headroom, every holder, every lease connected without holding resources,
  and every waiter in order with its ETA. A five-minute chart, accumulated
  while the page is open, separates Sparkwing job reservations, the host
  reserve, measured external applications, and total capacity. An external
  sensor gap remains a gap rather than becoming zero. Mirrors `sparkwing
  queue`.
- **Fleet section**: the caller's team's granted runner identities, accepted
  observations, active jobs and measured headroom from one store snapshot.
  Distinct credentials with the same display name stay separate. `last_seen`
  records an accepted poll or renewal, never a future lease deadline. A busy
  runner's heartbeat does not advertise a free slot or refresh headroom.
  Runner and queue views share the same snapshot from the request's tenant
  handle. Missing adapters refuse the read with `policy_missing`.
  Home reads recently failed pipelines from the caller's team-scoped runs.
  Database, object-store, auth and slow-response problems still degrade their
  service. The controller health API keeps its own status.

The run node list and DAG show a small location icon for known execution sites.
Hover or focus the icon to see the runner or repository. Machine, Sparkwing
Cloud, GitHub Actions, and cluster execution use distinct icons; unknown
locations leave the space empty. Node names use the available row width and
keep their full name in a tooltip.
Selecting a node shows its execution history in the run detail's Summary tab,
below the run and node summary. A single attempt occupies one compact row.
Every durable attempt retains its executor kind and name, run link, timestamps,
outcome, and retry link when the controller recorded one. In-process trigger
nodes record the trigger claimant. Claimed nodes record the selected runner or
the claim holder; Kubernetes Jobs record their pod hostname; GitHub Actions jobs
record the repository and workflow run ID. Local runs record the machine
hostname. Metered runner attempts record cloud placement. The controller also
derives execution sites for older attempts from stored claim holders and, while
the claim still matches, the credential. A recorded platform appears with its
attempt; a missing platform remains unknown. The panel says unknown only when
the stored attempt and matching claim have no usable executor identity.

- **Capacity page**: the same host ledger with the subtraction behind
  each Available cell written out, then every measured pipeline with the
  charge it resolves to (the live form of `sparkwing runs stats
  --sizing`), and, per pipeline, the stored sample window with the run
  each percentile charge was ranked out of marked. Use it to check a
  charge by hand: the p95 the panel marks and the price it shows come
  from the rows on screen, so a charge no sample supports is visible
  rather than inferred. Host figures refresh every 2 seconds; learned
  pricing every 10. With no daemon running the host section reports that
  and the pricing table still reads from the runs store.

## Data retention

Leased maintenance removes eligible finished runs and metrics under separate
retention policies. A self-hosted run window defaults to disabled. Each pipeline's
newest successful run and output remain pinned, while log classes expire
independently. Explicit pruning uses `sparkwing runs prune`. See
[tenant limits](limits.md#what-prunes-automatically) for policy and native
integration boundaries.

## Service logs

`sparkwing-controller` and the runner's `start` and internal `launch` modes
write service logs to stderr.
`--log-format` picks `text` (the default) or `json`, and `--log-level` picks the
lowest level written: `debug`, `info` (the default), `warn` or `error`. A value
the service does not know stops it at startup. With an OTLP logs endpoint
configured, the same records also go to the collector.

The controller logs the expected HTTP 503 for unavailable Cloud job metrics at
`info`. Database health probes retry a network failure once before reporting a
failure. A recovered probe writes the normal `info` request log. Exhausted
network retries on the readiness route return HTTP 503 and log at `warn` with
the cause. Twelve consecutive failed probes produce one `error` diagnostic;
later failures log at `debug`. The first successful probe logs one `info`
recovery and resets the streak. Other server faults retain `error` diagnostics.

## OpenTelemetry

Every sparkwing service initializes OpenTelemetry and exposes a
Prometheus `/metrics` endpoint. Set `OTEL_EXPORTER_OTLP_ENDPOINT` to
additionally export traces and structured logs via OTLP.

### Prometheus /metrics

Always active on every service; scrape it with your Prometheus.

The controller serves `/metrics` to a deployment bearer with `operator.metrics`
or `operator.limits`, or an authorized operator-console session, because the
run counters name every team's pipelines. The same policy applies on either
listener. Give a scraper its own `operator.metrics` credential, which reads
`/metrics` and nothing else:

```bash
sparkwing operator tokens create --principal metrics-scraper --scope operator.metrics -o plain
```

Store the printed bearer where the scraper reads it, such as a Prometheus
`authorization.credentials_file`.
`sparkwing-controller --metrics-addr 127.0.0.1:9090` moves the endpoint onto its own listener,
and the API listener then answers `404` for `/metrics`. In `sparkwing-full`,
`controller.metricsPort` passes that flag and exposes the port on the
controller container only; the controller Service does not publish it,
so an in-cluster scraper reaches it by pod address. The controller
refuses to start when that port is already taken.

### OTLP export

When `OTEL_EXPORTER_OTLP_ENDPOINT` is set, services export over OTLP/HTTP
to that endpoint:

- **Traces** via `otlptracehttp` (run + HTTP spans).
- **Logs** via `otlploghttp` (structured logs with trace correlation).

Each endpoint variable that is set (`OTEL_EXPORTER_OTLP_ENDPOINT`,
`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT`) must
be an `http://` or `https://` URL with a host. Otherwise the service or runner
refuses to start, and the error names the variable but not its value, which
can carry credentials. A malformed endpoint therefore never sends
`OTEL_EXPORTER_OTLP_HEADERS` to the exporter's default `localhost:4318`.

Metrics stay on the Prometheus `/metrics` endpoint. There is no
in-cluster OTEL collector required; point the OTLP endpoint at whatever
backend you run (e.g. Tempo for traces, Loki for logs).

### Metrics reference

**Controller** (`sparkwing-controller`, Prometheus):

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `sparkwing_pending_nodes` | Gauge | (none) | Claim-queue depth (ready, unclaimed nodes of active runs) |
| `sparkwing_active_runners` | Gauge | (none) | Distinct runners with a non-expired lease in the last 2 minutes |
| `sparkwing_http_requests_total` | Counter | `method`, `route`, `status` | HTTP requests the controller answered |
| `sparkwing_http_request_duration_seconds` | Histogram | `method`, `route` | HTTP handling latency |
| `sparkwing_object_store_requests_total` | Counter | `class`, `outcome` | Object-store requests by class (`put`, `get`, `list`, `delete`) and whether the budget let them reach the store |
| `sparkwing_object_store_trips_total` | Counter | `class` | Times a request class exhausted its budget and began refusing requests |
| `sparkwing_object_store_tripped` | Gauge | `class` | 1 while a request class is refusing requests |
| `sparkwing_object_store_bucket_bytes` | Gauge | (none) | Bytes the bucket holds, counted per write and replaced by each measurement; absent while no ceiling or warning mark is set |
| `sparkwing_object_store_bucket_objects` | Gauge | (none) | Objects the bucket holds, counted per write and replaced by each measurement; absent while no ceiling or warning mark is set |
| `sparkwing_object_store_bucket_ceiling` | Gauge | `unit` | The configured ceiling, by `unit` (`bytes`, `objects`); 0 while that unit is unlimited |
| `sparkwing_object_store_bucket_ceiling_frozen` | Gauge | (none) | 1 while the bucket is over its ceiling and object writes are refused |
| `sparkwing_object_store_bucket_ceiling_freezes_total` | Counter | (none) | Times the bucket crossed its ceiling and began refusing object writes |
| `sparkwing_object_store_bucket_ceiling_refused_total` | Counter | (none) | Object writes the ceiling refused |
| `sparkwing_object_store_bucket_ceiling_measurement_incomplete` | Gauge | (none) | 1 while the last measurement stopped early and was discarded |
| `sparkwing_principal_throttled_total` | Counter | `route_class` | Requests a request budget refused with `429` (`claim`, `heartbeat`, `idle_poll`, `token`, and `inflight_reserve` when a team's in-flight reserve for lease renewals and running job results is also spent) |
| `sparkwing_inflight_reserve_admitted_total` | Counter | (none) | Lease renewals, node transitions and step start and finish reports a team's in-flight reserve admitted after its request budget refused them; a rising count means a team is living on its reserve |
| `sparkwing_request_rate_alarm_total` | Counter | (none) | Minutes in which the controller served more requests than `--requests-per-minute-alarm`; it refuses nothing |
| `sparkwing_egress_day_bytes` | Gauge | (none) | Bytes the process has sent to clients in the current UTC day |
| `sparkwing_egress_daily_alarm` | Gauge | (none) | 1 while the process is past `--egress-daily-alarm-bytes`; it refuses nothing |
| `sparkwing_signups_total` | Counter | `outcome`, `reason` | New accounts: `admitted` (reason `none`, or `invitation` for a waitlisted account that joined a team by invitation while the sign-up gate was open and under its limits) or `waitlisted` with the reason (`deployment`, `launch_capacity`, `operator`, `hourly_signups`, `daily_signups`, `github_account_age`) |
| `sparkwing_signup_gate_closed_total` | Counter | `reason` | Times the sign-up gate closed itself because admissions crossed the hourly or daily limit: new accounts, or waitlisted accounts joining a team by invitation (`hourly_signups`, `daily_signups`) |
| `sparkwing_signup_velocity_warnings_total` | Counter | (none) | Times the last hour's new accounts crossed the sign-up warn threshold, once per crossing; it closes nothing |
| `sparkwing_queue_depth` | Gauge | `state` | Each unfinished job of an active run counts once: `waiting`, `ready`, `claimed`, `running`, `approval_pending`. A held job stays claimed until recovery commits, including after lease expiry. Jobs retained by a finished run do not count. |
| `sparkwing_claim_unavailable_total` | Counter | (none) | Claim requests answered `503`, which a runner retries after the interval the response names |
| `sparkwing_claim_empty_total` | Counter | `claimant` | Queued claim polls that matched no unit, by claimant (`launcher`, `runner`, `here`). A launcher that only polls empty while runs wait matches none of their units |
| `sparkwing_runners_live` | Gauge | `label_set` | Runners that polled for a claim inside the liveness window, by the label set they advertised |
| `sparkwing_live_runners` | Gauge | (none) | Runners that polled for a claim inside the liveness window, across every label set |
| `sparkwing_node_seconds_total` | Counter | `placement` | Node execution seconds: `cloud` is what the ledger has finished charging for, `local` is what this controller process settled for unmetered credentials |
| `sparkwing_credits_balance_micro` | Gauge | (none) | Micro-credits left to spend |
| `sparkwing_credits_granted_micro_total` | Counter | `kind` | Micro-credits granted over the ledger's life, by whether the operator paid for the grant (`free`, `paid`) |
| `sparkwing_credits_reversed_micro_total` | Counter | (none) | Micro-credits refunded payments took back out of the ledger, reported positive; a reversal never joins the granted series, so summing that series over `kind` stays the money paid in |
| `sparkwing_credits_reserved_micro_total` | Counter | (none) | Micro-credits claims reserved up front |
| `sparkwing_credits_charged_micro_total` | Counter | (none) | Micro-credits execution billed |
| `sparkwing_credits_refunded_micro_total` | Counter | (none) | Micro-credits returned to claims whose machine never started, or whose setup the platform failed |
| `sparkwing_credits_storage_micro_total` | Counter | (none) | Micro-credits retained bytes billed; this series buys no runner time, so the charged series does not carry it |
| `sparkwing_requests_by_principal_total` | Counter | `credential` | Requests that authenticated, by capability subject: `account`, `machine`, `service`, `operator`, `local`, `anonymous` or `other` |

`sparkwing_node_seconds_total{placement="cloud"}` is the billing line, and it
comes from the credit ledger rather than from a request handler. A metered claim
reserves its first [billing slice](billing.md#metering) up front, and each renewal reserves the next. The series
leaves a node's reservation out until billing starts on the machine that runs
it, and a trigger's until its claim settles, so queueing and Kubernetes
provisioning add no cloud seconds and a claim whose machine never started
returns its whole reservation. Once billing starts, renewals charge the
seconds used, and final settlement refunds the unused part of the last slice. Two refunds return billed seconds and lower the series: a
node setup the platform fails before execution, and a trigger claim requeued
before its run started, which also returns what its heartbeats charged. A node stopped
by a funding refusal settles at its drain deadline at the latest.

The `local` series counts what this controller process settled for an unmetered
credential, read from the claiming credential recorded on the node, and it
restarts at zero with the process. A node whose claiming credential has since
been revoked counts under neither placement, because guessing would bill the
operator's own capacity for cloud work. Only a metered credential moves
credits, so the `sparkwing_credits_*` totals are paid work by construction and
carry no free-versus-paid split; the split an operator wants is
`sparkwing_node_seconds_total{placement}` for work and
`sparkwing_credits_granted_micro_total{kind}` for funding.

Per-run and per-team attribution lives in the ledger, not in the metrics:
`GET /api/v1/credits/history` returns each charge with its run and node. A run
id would mint one series per run, so the exported counters sum the seconds and
name only the placement.

The `route` label is the pattern the controller registered the request
against, so every path parameter reaches Prometheus in its declared form
(`/api/v1/concurrency/{key}/state`, `/api/v1/runs/{id}`) and a run id,
concurrency key or artifact digest never becomes a label value. A request
that matches no route is labeled `other`, and so is any `method` outside
the seven the controller answers, so neither an unrecognized path nor an
invented request method can grow the series count.

`sparkwing_runners_live` carries a label a runner writes for itself, so the
exporter sorts and deduplicates each advertised label set and collapses a set
longer than 120 bytes onto `label_set="other"`. When more than 32 distinct sets
are live, the busiest 31 keep their own series and the rest are summed into
`other`, so a set invented to sort first cannot displace a real fleet. A tie in
size goes to the set already reported, so a newcomer cannot displace a fleet
that was there first. Each sweep deletes the series for a set it no longer
sees, which is what keeps the metric from growing with every label array a
runner has ever sent.

A gauge with no children is absent from the exposition, so
`sparkwing_runners_live == 0` never evaluates when the fleet is empty. Alert on
`sparkwing_live_runners`, which carries no labels and is always present, and
read `sparkwing_runners_live` for the composition of the fleet rather than for
its size.

Principal identity never becomes a label. `sparkwing_requests_by_principal_total`
carries the credential's kind; principal names, token prefixes, holder ids and
run ids stay out of every series.

Sampled series do not refresh at scrape time. `sparkwing_queue_depth`,
`sparkwing_runners_live`, `sparkwing_pending_nodes` and
`sparkwing_active_runners` refresh on the controller's reaper loop every 10
seconds, bounded by an index over the nodes that have not finished. The
`sparkwing_credits_*` family and `sparkwing_node_seconds_total{placement="cloud"}`
refresh every 5 minutes, because the ledger sums scan a table that grows with
every charge and is never pruned; read them as a slow-moving billing figure
rather than a live gauge. Those totals come from the ledger rather than an
in-process counter, so they survive a controller restart.

## Object-store request budget

Every object-store client a Sparkwing process builds draws on one
request budget. The budget counts `put`, `get`, `list` and `delete`
separately, each against an optional per-minute rate and an optional per-day
total. Both are off by default, so the budget counts requests and refuses
nothing until an operator sets one. A class that spends a budget it has
trips: further requests of that class are refused with an error naming the
class and the limit, and nothing is queued. Classes are independent, so a tripped `put` budget leaves reads
serving until their own budget trips.

The budget counts billed attempts, not API calls. It sits inside the AWS
SDK's retry loop, so a call the SDK re-sends four times spends four
units, which is what the object store charges for.

The guard exists because a retry loop against a failing bucket bills per
request and the bill arrives hours later. The budget is shared by every team
on the process, so it cannot tell a runaway caller from healthy demand at
scale, and a stop it enforces refuses every team's uploads at once. Per-team
budgets do the ordinary enforcement. Operators can enable a shared minute or
daily stop as an emergency cost brake.

Set them on the controller with `--object-store-budget`, a
comma-separated list of `class:window=count` entries such as
`put:minute=1200,put:day=200000`, where the class is `put`, `get`, `list` or
`delete` and the window is `minute` or `day`. A count of `0`, or a class and
window the list does not name, is unlimited. Every other process runs
unlimited.
A class tripped by its per-minute rate clears when that minute rolls, so
one burst costs a minute of refusals rather than a day of them. An opt-in day
budget bounds the total. A class tripped by its per-day budget
clears when the day window rolls, or earlier with a reset.

### One budget per process

The budget belongs to a process, not to a cluster or a bucket. A
controller, each `sparkwing run`, each worker and each runner agent
builds its own, and they do not aggregate: N
processes on the same bucket can spend N budgets. Size the numbers for
what one process should ever need, and read the AWS-side budget action
and CloudWatch alarm as the layer that sees the whole account.

The same split decides the remedies. `sparkwing operator object-store
reset-breaker` reaches the controller process and nothing else, so a
refusal inside a local `sparkwing run` clears when its window rolls or
the process restarts. The refusal message names the controller's remedies.

The controller reports its own budget on `GET /api/v1/operator/health` under
`object_store`, names every tripped class in `problems`, and exports the
three `sparkwing_object_store_*` metrics above. The health summary names
the classes and not their limits.

Read a controller's budget, and clear a tripped one, with:

```bash
sparkwing operator object-store status --profile prod
sparkwing operator object-store reset-breaker --profile prod
```

A reset clears every tripped class and both window counters. Lifetime request
and trip totals survive so the
metrics keep their history. A budget that keeps tripping wants a larger
limit or a caller that stops retrying, not a repeated reset.

## Storage ceilings

Per-team quotas and deployment ceilings have separate scopes. The controller's
object-store policy can freeze writes at a byte or object-count ceiling while
retaining reads and deletes. A refusal names the ceiling and measurement.

Public health exposes freeze, warning and incomplete-measurement flags without
revealing stored totals. Deployment object-store authority opens detailed state
through `GET /api/v1/operator/object-store/breaker`. Native backend enforcement
and deployment configuration remain integration checks.

### The controller's bucket ceiling

Every ceiling is unlimited by default, so an install that sets nothing
sees no change. Set the controller's with:

| Flag | Meaning |
|--------|-------------|
| `--max-bucket-bytes` | Stored bytes at or above which object writes freeze |
| `--max-bucket-objects` | Objects at or above which object writes freeze |
| `--warn-bucket-bytes` | Stored bytes at which health reports a warning |
| `--warn-bucket-objects` | Objects at which health reports a warning |
| `--bucket-reconcile` | Gap between bucket measurements, hourly by default |
| `--bucket-store` | Store URL the measurement reads, such as `s3://bucket/prefix` |
| `--bucket-measure-pages` | Listings one measurement may spend, 1000 by default |

Counting costs nothing per request. Every write the process sends adds
its own bytes to a running total, and the controller replaces that total
with a measured one on the reconciliation interval, because the running
count drifts: an overwrite counts its key twice and a delete cannot know
what it removed. A multipart upload counts its bytes on the parts and
its key on the completion, so one upload counts once; an abort counts
nothing and is never refused, because aborting is how a frozen bucket
sheds an upload in flight.

The measurement is one paginated listing of the artifact store, which
object stores bill per thousand keys, so an install that wants the
ceiling without the listing sets `--bucket-reconcile 0` and accepts the
drift. `--bucket-store` names the store the measurement reads; the
controller measures it on the interval only while a ceiling or warning mark
is set, and serves none of it. Without one the controller publishes no bucket
totals: the gauges are absent, health has no `ceiling` block, and the breaker
route reports `measured: false` beside a count of this process's own writes.
A multi-team controller that sets one needs `--bucket-store`.
A controller pointed at no store, or at a backend that cannot total
itself, keeps the running count. The running count starts at zero on
restart, so a controller with no measurement source sees only what it
has written since it started.

The ceiling is the controller's alone; no other process takes one.

The controller measures on its ordinary timer. Measurement requests sit outside
the object-store request budget, because totalling a million-object bucket would
otherwise spend an operator's per-minute list budget and refuse other readers. The walk
is bounded at `--bucket-measure-pages` listings (1000 by default, a thousand
objects each) and at half the reconciliation interval, whichever comes first.

A measurement that stops at either bound is discarded rather than folded
in, because a total short of the truth would thaw a store that is still
full. A measurement that fails, such as a listing the bucket's policy
denies, is discarded the same way. The ceiling then reports
`measurement_incomplete` on health, with a `problems` entry, and in
`sparkwing_object_store_bucket_ceiling_measurement_incomplete`; the
controller log and the breaker route's `measure_error` name the error.
It keeps counting writes until a measurement finishes. A bucket that keeps
reporting incomplete wants a higher `--bucket-measure-pages`, which is
the bound that binds first, and then a narrower prefix or S3 Inventory
in place of the listing.

`GET /api/v1/operator/health` reports `object_store.ceiling` as `enforced`,
`frozen`, `warning`, `measurement_incomplete` and `measured_at` alone,
whenever a ceiling or warning mark is set; the totals
and the ceilings sit behind the admin-scoped
`GET /api/v1/operator/object-store/breaker` and on `sparkwing operator object-store status`, which also reports `counted_at` (when the running
count last moved) and `reconciled_at` (when the bucket was last
measured). Alarm on
`sparkwing_object_store_bucket_ceiling_frozen` for the freeze and on
`sparkwing_object_store_bucket_bytes` against
`sparkwing_object_store_bucket_ceiling` for the approach; S3 publishes
`BucketSizeBytes` and `NumberOfObjects` daily at no charge, which is the
same signal from the account side.

To clear a storage freeze, raise the ceiling or delete objects until the next
measurement puts the bucket under it. With `--bucket-reconcile 0`, restart the
controller to take a new measurement after cleanup. Request-budget resets leave
the storage ceiling in force.

## Egress budgets

The controller authorizes logical data reads before signing short-lived download
URLs. A signed URL is charged when issued and remains usable for its lifetime.
The download counter is an abuse bound, because it cannot count every reuse of
an already-issued URL.

Log reads stay controller-proxied, reauthorize each read and meter exact egress.
They remain exempt from the team's daily data-download cap so a team can read
why its work failed.

Run-rate and usage quotas use store-wide counters. Request-rate, stream and
download overload guards are per replica. A deployment-wide usage limit must
not be presented as a process-local limiter. The supported topology is one
controller replica while cross-replica live fan-out remains unfinished.

Operator object-store settings use deployment authority. A team-admin credential
cannot change those ceilings. See [tenant limits](limits.md) and
[self-hosting](self-hosting.md#bound-storage-growth). Native accounting and
backend composition require separate acceptance evidence.

If `runs status` cannot find the selected run, run `sparkwing runs list` in the
same profile and team, then retry with an ID from that list.

## Run startup timing

`runs status --run ID` and `runs timing --pipeline NAME` include recorded startup
boundaries in pretty output and a `startup` array in JSON. The existing run wall
buckets still begin at plan acceptance; startup observations can precede that
boundary and do not add to those buckets. Plain timing output remains a list of
job names.

Each observation names its scope (`trigger`, `plan`, `eval`, or `node`), claim
generation, and, when applicable, job, source generation, attempt and Pod UID.
`at` is a milestone timestamp. Preparation spans also carry `started_at`,
`duration_ms` and `success`. Compare boundaries within one claim and Pod;
controller and runner clocks can differ, so a negative cross-clock interval is
clock uncertainty, not negative work.

Owner claim milestones use the original award capability's persisted issuance
time, returned in run detail as `owner_claims[].awarded_at`. They are derived on
reads, with no diagnostic write or work on the claim path. Lease settlement and
bootstrap exchange do not change that original timestamp. Once expired awards
are pruned by credential retention, those historical milestones are unknown.
Cloud records retain Job creation, Job activation from `Job.Status.StartTime`,
and Pod creation, so directly bound Pods can be diagnosed
without inventing a scheduler timestamp. The Cloud launcher records
`pod_scheduled` from the PodScheduled condition, `image_pull_started` and
`image_pulled` from that Pod UID's run-node container events, and
`container_started` from its running or terminated state. `image_pulled` can
mean the image was already present. These timestamps describe the run-node
container, including any preceding init-container wait. Missing Kubernetes
events remain `null`; container start does not invent an image-pull timestamp.
The launcher needs read access to Events in its job namespace. After container
start, it tries Events at most three times, counting failures too. Missing
image boundaries then remain unknown. A missing Job start time stays unknown
even when an activation request annotation exists.

Source preparation records checkout, engine selection, SDK installation,
prepared-artifact restore/publication, describe and plan spans. Successful
checkout adds `source_acquired`; successful installation adds `sdk_ready`.
A verified prepared restore provides both milestones. Claimed native jobs retain
their preparation spans until their attempt log exists, then write them before
SDK execution. A claim that fails before creating an attempt has no attempt log.
The CLI reads the first 128 lines of each source/attempt log for these receipts;
older, pruned or incomplete logs can leave boundaries unknown. Failed diagnostic
reads show `startup_unavailable` or `preparation_unavailable` while status
remains available. Status follow
refreshes them even when the run's state has not changed.

SDK cache diagnostics use fixed outcomes: `hit` reuses an executable, `miss`
finds no reusable prepared artifact, and `compile` builds a Go pipeline locally.
`bytes_fetched` counts pipeline/prepared-artifact cache bytes, excluding Go
module and npm dependency traffic. A local binary-cache hit or compile fetches
zero executable-cache bytes; a prepared restore counts the transferred archive.
Unknown byte counts are absent, rather than zero. TypeScript's npm cache outcome
and dependency-tool network bytes are not measured. Installation runs inside the
pipeline's selected engine; older selected engines omit cache diagnostics even
when the controller and runner have been upgraded. Release and select an engine
containing this instrumentation to measure its install-cache outcomes.

Cloud runner process logs also emit `Cloud startup` records with fixed `stage`,
`duration_ms` and `success` fields. These records are emitted as each operation
returns, including failures, and contain no error bodies, credentials or URLs.
They are process logs, not durable startup receipts in `runs status`.

| Stage | Timed boundary |
| --- | --- |
| `bootstrap_docker` | Workload wait for Docker readiness, through its existing timeout |
| `bootstrap_seed_barrier` | Join of the concurrent Go seed copy after Docker readiness |
| `bootstrap_exchange` | Bootstrap credential exchange RPC |
| `bootstrap_renewal` | Initial authenticated renewal RPC before native service binding |
| `launcher_claim_received` | Successful award receipt in the launcher process, a zero-duration marker |
| `launcher_claim_applied` | Award receipt to its first launch call, before preparation revalidation |
| `launcher_preparation` | Preparation acknowledgement and initial keeper readiness |
| `launcher_reservation` | Job construction and node reservation, including an existing predecessor-retirement retry |
| `launcher_capacity_observed` | Capacity container's reported start to successful Job creation and admission validation |
| `launcher_capacity_release` | Capacity Pod lookup and deletion request |
| `launcher_capacity_delete` | UID-fenced placeholder Pod DELETE request inside node reservation, once per consumed Pod |
| `launcher_capacity_removal` | Wait after DELETE until that Pod UID disappears from the API, once per consumed Pod |
| `launcher_job_create` | Suspended Job creation request |

Docker readiness and seed copying still overlap. The seed barrier measures only
the remaining wait, not total copy time. A failed seed copy still starts cold.
Exchange and renewal success describe the RPC result, before subsequent binding
or cancellation checks. Launcher preparation and reservation omit expected
capacity/predecessor wait results. Successful preparation can still repeat while
an award waits. Launcher records carry run, unit and claim generation;
bootstrap records do not, and are told apart by the Pod whose log carries them.
Claim receipt and application each emit once per delivered award. Their log
timestamps distinguish controller delivery from the first launch call, and
application duration measures the launcher queue. Placement retries emit no
additional claim application record. A ready award takes priority over the next
full reconciliation within the bounded claim burst. Launch still revalidates
the award before reserving a node.

`launcher_capacity_observed` is emitted from launch only after Job creation and
admission validation succeed, when reservation captured the award's capacity
container start before deleting its Pod, or the later capacity release read
provided that start. Abandonment and failed Job creation emit no capacity
observation. The interval includes polling, reservation,
capacity release and Job creation, and overlaps the local operation spans. Its
Kubernetes-to-launcher clock interval is clamped at zero if negative. Kubernetes
reports the container start in whole seconds, so this interval can read up to
about 1 s long. The other durations use process-local monotonic time.
Capacity delete and removal are
separate parts of reservation. Removal retains the isolation barrier before Job
creation and measures API object disappearance, not kubelet teardown. Capacity
release measures the later lookup and deletion request. Job creation ends before
Secret publication and activation. Do not add overlapping stages or infer absent
boundaries as zero.

## Annotation request timing

Native hosts trace annotation dispatch, its fresh parent-authentication checks,
binding check and persistence RPC. Controller-client spans use method and route
templates, and propagate trace identity to controller server spans. They record
bearer-provider timing and HTTP connection, DNS, dial, TLS, request-write,
first-response-byte and response-body/decode phases when those phases occur.
A reused connection has no DNS, dial or TLS phase.

Native SDK service RPCs share the host timing observer, including services other
than annotations.

Runner `start`, `warm` and `run-node` export these traces when the existing
`OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set.
They use `OTEL_TRACES_SAMPLER_ARG` and flush for at most five seconds on exit.
`run-node` puts its requests under one `runner run-node` root span, because it
runs one bounded unit. `start` and `warm` can run for days, so each request or
annotation starts its own trace and gets its own sampling decision; they record
only a short `runner start` or `runner warm` startup span. `--help` starts no
exporter and does not wait for a flush.
Exporter failures report a fixed warning without endpoint values or response
bodies, and OTel's internal logger is silenced. A malformed endpoint stops the
command before it starts, as described under OTLP export. Flush cannot change the command's already-decided exit outcome.
With neither trace endpoint configured, they start no exporter. This does not
configure a CLI or wingd exporter or enable runner log export.

On any host, one of these operations taking at least one second also produces
a best-effort `request_timing` diagnostic in the job's existing run log:

| Operation | Covers |
| --- | --- |
| `nodehost.annotation` | the whole SDK annotation request, through its acknowledgement |
| `nodehost.parent_auth` | one fresh parent-authentication check |
| `nodehost.binding` | the binding check |
| `nodehost.annotation_write` | annotation persistence, after authorization |
| `controller <METHOD> <route>` | one controller RPC, with its HTTP phases |
| `controller.bearer` | fetching the controller credential for one RPC |

No collector is required. Read it with `sparkwing runs logs --run RUN --job JOB -o json`.
The host adds `host_request_timing: true` after secret masking; SDK protocol
records cannot set that stamp, and SDK events using the reserved kind are
renamed `sdk_request_timing`. CLI plain/pretty output and the dashboard hide
host-stamped request timings even if masking changed their event name.

Timing attributes contain a host-generated request correlation ID, the SDK
route template such as `POST /node/v1/summary` (never the request path), the
operation, UTC start, elapsed milliseconds, success and phase offsets in
milliseconds from operation start. Nested durations overlap and must not be
added. Repeated phases identify retries; at most 128 phase entries are retained, with
`dropped_phases` reporting overflow. Trace/span IDs are included when available.
Names come from host constants or route templates, never URLs, credentials,
annotation text, request bodies or error messages.

A bounded, nonblocking host queue isolates diagnostic capture from request
acknowledgement. Later records report queue/delivery loss as `dropped`.
Queued records retain the log stream captured at SDK delegation. Closing that
stream discards a late record; it cannot enter a successor attempt.
Diagnostics append only to an already-bound log stream, share its byte and
retention limits, and ride the next ordinary log cut or final seal. Host
shutdown stops intake and delivers records already queued, waiting at most two
seconds. A closed stream, a record arriving after shutdown starts, a delivery
still running at that bound or queue overflow can discard a diagnostic.
Missing records therefore do not prove that a request was fast.

## Runs are queued and nothing starts

Run `sparkwing runs status --run <id>` to see when the controller created the
run. If the local runner's owner slots are full, status and `sparkwing queue
list` show how many slots are in use and which sampled runs are still waiting
for a claim. On the local runner a run holds a slot only while it fetches
source, compiles its pipeline and plans. After that its jobs wait in the
machine queue.

Run `sparkwing runs timing --pipeline <name>` after runs finish. The creation
through plan acceptance interval includes waiting for a claim, preparation,
and planning. Compare it with the startup milestones and the wall time
measured after the run starts.

After three minutes without a claim, the controller logs the pending count,
the oldest wait, and sampled slot occupancy when available. The controller
journal records the same warning as `runner_claim_wait`. Use `sparkwing daemon
events` to inspect it. Look for the run ID in the local runner's `runner.log`
to correlate the claim, source preparation stages, plan seal, and release.

On Unix, send `SIGUSR1` to the local runner PID to write its goroutine stacks
to `runner.log.stacks` beside its log. Use the runner PID for the state home
you are diagnosing. Windows does not support this signal. The controller
keeps five rotated archives, from `d.log.1` through `d.log.5`, with the newest
first. Each archive holds at most 2 MiB. The active log has a periodic 1 MiB
rotation threshold and can grow beyond it between checks.
