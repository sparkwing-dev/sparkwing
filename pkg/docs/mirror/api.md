# Controller HTTP API

Reporting reads use the shared capability policy and the authorized resource's team. This includes run lists, receipts, attempts, steps, events, approvals, debug pauses, pipeline lists and latest runs, trends, runner views, sizing and logs. Unbound machine roots and deployment credentials cannot substitute for team membership. Work and trigger claims receive only the read alternatives declared for their bindings.

Latest pipeline reads select verified default-branch runs by default. Pass
`from_any_run=true` to include other runs. A job or owner capability can use that
opt-out only when its plan declares `from_any_run: true` on the pipeline reference.
Direct cross-run job-output reads enforce the same requirement.

Run receipts use the same response on HTTP and the local API socket. Each step
identifies its job with `job_id`. Receipts omit raw invocation metadata and local
store locations.

Job reports expose `output_digest` from the job's committed output record.
Receipts include that digest as `sha256:<digest>` in `identity.outputs_hash`,
including outputs copied from a memo. Collected records omit the digest.
The receipt checksum binds these output digests along with the public input,
plan and job observations. Receipts do not bind artifact manifests.
`receipt_sha` is an unsigned checksum, not a signature or an attestation;
clients display the controller response without verifying it.

Job logs use `/api/v1/runs/{run}/jobs/{job}/logs`, with `/stream` and `/completeness` beneath it. The old `/runs/{run}/logs/{job}` paths are removed. Use `/api/v1/runners` instead of `/api/v1/agents`, `/api/v1/approvals` instead of `/api/v1/approvals/pending`, and `/api/v1/sizing` or `/api/v1/sizing/explain` instead of `/api/v1/capacity/profiles`. Read debug pauses at `/runs/{run}/debug-pauses`. The `paused` alias is removed.

Schedule reads and writes use `/api/v1/schedules`. Repository replacement uses
`PUT /schedules/repos`; repository deletion uses `DELETE /schedules/repos`.
Delete one schedule with `DELETE /schedules/{schedule}`. The `/api/v1/crons`
family and `POST .../disarm` are removed. Reads require member `runs.read`;
writes require member `runs.control`. List queries accept `all` and `next`;
detail queries accept `fires` and `next`, including zero. Overrides preserve
explicit empty argument sets, empty zones and zero catch-up.

Repository schedule registration returns `422 plan_failed` when source ref
resolution finds an unreachable or unknown repository, refused Git credentials,
or a missing ref. The message names the repository and ref and asks the caller
to check the URL, credentials and ref. These refusals are logged at info and
leave schedules unchanged. Server faults, such as a missing Git executable,
return `500 internal` and are logged at error.

Approval decisions use `POST /runs/{run}/approvals/{job}` with `resolution`
(`approved` or `denied`) and optional `comment`. The authenticated identity
supplies the approver. Success returns `{"approval":{...},"replayed":false}`.
Approval reads and decisions use `job_id`. The approval-request HTTP route is
removed; the run owner creates gates through its execution lifecycle.

Schedule run-now, approval decisions and debug-pause creation require one
`Idempotency-Key` header. Debug-pause creation accepts `job_id`, `reason` and
optional `expires_at`, with the run selected by the route. Caller-supplied
approvers, release fields, run selectors and legacy `node_id` fields are refused.
Embedded controllers supply `WithScheduleWriter` and `WithRunControlWriter`;
these adapters recheck authority and commit state, events and replay together.
Missing transaction adapters return `policy_missing`.

Team invitation, billing and storage reads use the same capability
boundary, as do GitHub App installation, repository, trigger and extra-repository
reads. Billing availability is checked after authentication.
The API's `/metrics` route requires a deployment credential with
`operator.metrics` or `operator.limits`, or a verified console session. A
dedicated metrics listener applies the same policy.

The CLI, runners, fetched engines and dashboard use `/api/v1`. The local
controller exposes the same messages and authorization policy over its private API
socket. The [HTTP reference](api-reference.md) is generated from the shared
capability table. It includes node-host and external-proof routes with their
separate audiences.

Inventory lists and run detail collections accept `limit` and an opaque
`cursor`, default to 50 rows and accept at most 200 per page. Responses retain
their named collection field and include `next_cursor` and `truncated`. Pass a
nonempty `next_cursor` back as `cursor`, preserving the other filters, until
`truncated` is false. Raw array responses now use a named collection envelope:
`members`, `invitations`, `deliveries`, `pauses`, `deletions` or `jobs`, as
appropriate. The CLI and dashboard follow these cursors to display complete
inventories. Existing run, log, metric and other bounded-query pagination retain
their own limits.

`GET /api/v1/runs/{run}/jobs/{job}/artifacts` lists committed files under
current membership and `runs.read`. Listings use `limit` (default 50, maximum
200) and `cursor`, and return `artifacts`, `next_cursor` and `truncated` without
download credentials. Supplying one exact manifest `path` instead returns one
artifact and its signed `download` transfer. A download request accepts no
`limit` or `cursor`. The CLI keeps these signed URLs private and pages its
output separately with `sparkwing runs artifacts --limit N --cursor CURSOR`.

The repository's `api/openapi.yaml` is generated from the same policy and the
shared wire types. Each operation retains its complete authorization alternatives
under `x-sparkwing-policy`. JSON schemas preserve omitted fields, nulls and byte
encoding. Shared validators enforce constraints beyond those serialization shapes.
Operations without a documented success body carry `x-sparkwing-wire: undocumented`.
They do not inherit a body from a removed endpoint.

The shared wire contract and controller policy use the same route declarations.
Native deployment and storage composition require acceptance evidence beyond
client transport fixtures.

<!-- design:begin -->

## Authentication

A route requires one complete access alternative: credential class, every listed
grant, resource binding and liveness. Alternatives cannot supply one another's
missing checks. Ownership comes from a server lookup. A request cannot choose its
actor, granted runner identity, billing provenance or claim fence.

Capabilities, browser sessions and local peers pass the same applicable resource
checks. Operator-console sessions and deployment-admin capabilities have separate
powers. See [Authentication](auth.md) and [Security](security.md).

External routes name their own proof: GitHub webhook HMAC, payment signature,
GitHub Actions OIDC, browser CSRF/nonce or exact signed-object URL. A missing or
invalid credential returns 401. A live credential without the route's authority
returns 403. Resource conflicts use their canonical code, including `lock_held`.

A read-only member token lists the team's runs. `runs.read` grants reads and
nothing else; the token expires after one day:

```bash
SPARKWING_TOKEN=$(sparkwing tokens create --scope runs.read --ttl 1d -o plain)
curl -fsS -H "Authorization: Bearer $SPARKWING_TOKEN" \
  https://api.sparkwing.dev/api/v1/runs
```

Machine enrollment at `POST /api/v1/runners` requires a direct account session
with `runs.write` for a personal runner or `team.admin` for a shared runner.
The issuing transaction rechecks that authority, repository patterns, reserved
pools, the existing runner limit and active name uniqueness. Service issuance at
`POST /api/v1/operator/tokens` rechecks deployment authority and active service
names. Registration facts persist with the capability root. Machine claims retain
every ancestor's repository restriction, including after delegation and rotation.

## Errors and retries

HTTP errors use one envelope:

```json
{"error":{"code":"lock_held","message":"another holder owns this claim","hint":"wait for its lease"}}
```

The inner object requires a nonempty code and a string message. Optional `hint`
and `details` retain their declared string and object types. Clients accept
unknown additive fields and future codes. They reject duplicate keys, null
required fields, malformed bodies and nested envelopes without echoing the body.

A client-canceled request returns HTTP 499 (Client Closed Request) when its
response headers have not been sent. A request that a stopping local controller
cuts short returns HTTP 503 `unavailable`, so its client retries against the
successor controller. A named claim for a missing execution unit
returns HTTP 404. Neither case is a server fault.

The route's retry policy governs the shared HTTP/socket transport. Exact-body
retries preserve the body. Keyed intake keeps its idempotency key and body.
Claims, named claims and reconciliation can return a fresh bearer once, so a lost
response is never automatically replayed. Here intake and retry also suppress
replay. Lease recovery resolves an uncertain claim. A lost initial here bearer
requires a fresh trigger request. See [Here runners](hotfix-runner.md).

## Intake, execution and display

| Operation | Request | Response |
| --- | --- | --- |
| `POST /api/v1/runs` | `CreateRunRequest` | `CreateRunResponse` |
| `POST /api/v1/runners/claim` | `ClaimRequest` | `ClaimResponse` |
| `POST /api/v1/launcher/claim` | `ClaimRequest` | `ClaimResponse` |
| `POST /api/v1/runs/{run}/claim` | Named trigger `ClaimRequest` | `ClaimResponse` |
| `POST /api/v1/runs/{run}/plan` | `PlanSubmission` | `PlanAccepted` |
| `GET /api/v1/runs/{run}/snapshot` | Run selector | `ScheduleSnapshot` |
| `POST /api/v1/runs/{run}/jobs/{job}/reconcile` | `ReconcileRequest` | `ReconcileResponse` |
| `POST /api/v1/runs/{run}/jobs/{job}/transition` | `JobTransitionRequest` | `Applied` |
| `POST /api/v1/runs/{run}/jobs/{job}/steps/start` | `StepReportRequest` with state `running` | `StepRecorded` |
| `POST /api/v1/runs/{run}/jobs/{job}/steps/finish` | `StepReportRequest` with state `passed`, `failed` or `cancelled` | `StepRecorded` |
| `POST /api/v1/runs/{run}/jobs/{job}/steps/skip` | `StepReportRequest` with state `skipped` | `StepRecorded` |
| `POST /api/v1/runs/{run}/jobs/{job}/expansion` | `ExpansionSubmission` | `ExpansionAccepted` |
| `POST /api/v1/runs/{run}/finish` | `FinishRequest` | `Applied` |
| `POST /api/v1/runs/{run}/retry` | `RetryRequest` | `CreateRunResponse` |
| `GET /api/v1/runs/{run}` | Run ID or team number | `RunDetail` |

The wire types live in `internal/controllerwire`. Intake seals requested inputs
once. Acceptance seals checkout declarations, resolved settings and the validated
plan together. Retry retains the original request, source authority, SHA and
accepted seals, with the retrier recorded separately. It never rewrites the
original seal's identity to match the new run ID. Retrying a run whose
`inputs.uncommitted_changes` is true returns 400 `bad_request`, because the
changes were never stored. The field is omitted for other runs, including runs
recorded before it existed.

An owner that only needs the job lease can send
`X-Sparkwing-Reconcile-Award-Format: fence-v1` on a job reconcile request.
When the controller makes an execution award in that format, it sends
`X-Sparkwing-Reconcile-Award: fence-v1` and returns `fence` with the private
bearer, binding and lease expiry. The body identifies the award format even
when a proxy removes the response header. Older controllers return the full
`claim` with its accepted spec and plan. A request without a supported format
also gets the full award. Authentication and the lease binding apply to both
formats.

A run that a managed Git hook starts sends `X-Sparkwing-Gate-Hook` with
`pre-commit`, `pre-push` or `post-commit` on local intake. The controller seals
one known value as the request's `hook`, which sets the admission class default
and is part of the idempotency identity. It ignores an unknown or repeated value
and any `hook` in the body, so the intake body stays what a manual run sends.

A run whose checkout has uncommitted changes sends
`X-Sparkwing-Uncommitted-Changes: true` on intake, and the controller seals it as
`source.uncommitted_changes`. The CLI sends the header rather than the body field,
because a controller from an earlier release refuses a body field it does not know.

The runner that plans a hook run returns the sealed hook in the same header on
`POST /api/v1/runs/{run}/plan`, and the controller resolves the plan's settings
with it. A plan without the header comes from a runner that does not know hooks,
so the controller resolves its settings without the hook and the run keeps its
ordinary class. The sealed request keeps the hook either way. A header that
names a hook other than the sealed one fails with `spec_drift`.

Retry requires `mode=failed|all` and a nonempty `idempotency_key` in the request
body. The server rejects a missing or unknown selection before creating a run.
A failed-only retry carries an approval gate forward only when its transitive
dependents are also reused in the same transaction. If any dependent must run
again, the retry requests a fresh approval. Unknown generated descendants also
require a fresh approval. Run-control grants do not grant approval rights.

Fresh retry responses and idempotent replays report the new invocation's
`inputs.lineage`, including `retry_of`, `retrier` and `retry_reason`, matching a
fresh run-detail read.

Direct store consumers use `Store.ClaimUnit` for launcher and runner awards.
`Store.ClaimLaunch`, `LaunchClaim`, `LaunchClaimRequest`, `MinLaunchLifetime`
and `LaunchDeadlineSlack` are removed. HTTP consumers call `Claim` on the controller returned by
`client.NewEngineClient` with `EngineOptions.Launcher`. `Client.ClaimLaunch` is removed.
The granted service root supplies identity and metering. Claims persist their
fences, billing reservations and bootstrap credentials in one transaction.

Owner handoff keeps the awarded execution run ID separate from that original
seal ID. The host receives the inner request document and its canonical seal
hash, plus the accepted spec and plan when resuming. Local, here and runner
adapters preserve those inputs before host binding. Initial intake receipts still
require the returned run ID to match their newly created seal. Local, standalone
and here hosting derive the owner fence from the award and preserve the reason
when authority cancellation ends hosting.

Private claim and reconciliation responses carry execution settings, fences,
accepted inputs and fresh capabilities. Public `RunDetail` and `JobDetail` carry
safe display projections. Status clients never substitute a raw execution seal
for a display record.

A snapshot is one consistent scheduling read. Generator replay uses the exact
accepted body and source fence, including empty expansions. The persisted topology
stays authoritative. Held jobs receive a cancellation request while their current
holder retains result rights. A result replay compares the actor, operation,
fence and body digest. Holder start, retry, report and unstarted release include
`source_attempt`. Initial start uses zero. Later reports use the captured ordinal
returned by `Applied.attempt`. Omission and explicit zero remain distinct.
Other actors and causes omit the field. The store refuses a mismatched ordinal
and replays an identical transition without consuming another attempt.

Run completion returns the committed verdict in `Applied.outcome` and its reason
in `Applied.reason`. Local and remote hosts use that result for completion output and exit status
because cancellation can commit after their last scheduling snapshot.

Step reports carry a positive `source_attempt`, step ID, state, optional masked
error and optional start/finish timestamps. They carry no actor or claim fence.
The controller derives those from authorization and current state, compares the
source ordinal, and commits through the store's attempt-fenced step writer.
The host waits for `{"recorded":true}` before emitting its step diagnostic.
The controller commits these reports through the shared attempt-fenced writer.

A reported job result carries `failure: {job, stage, error}` when it has a
structured failure. The inner error retains its code, message, hint and details.
Recovery reads that same persisted failure. An outcome or reason cannot replace
its stage. The error-only result field is removed.

## Run listings

`GET /api/v1/runs?limit=20` with `Accept: application/json` returns full run details. Add `view=summary` to request
only identity, team, run number, status, state sequence, and start, finish and
cancellation-request times. Each row's `inputs` contains the requested pipeline,
repository, Git ref and SHA, agent and parent or retry lineage. The page returns
`"view":"summary"`. Both views use the same filters, number order and cursors,
except that `error` and `search` require execution details. Combining either
filter with `view=summary` returns HTTP 400.

A summary reads the stored listing fields independently of execution documents.
A run whose spec or plan cannot be decoded can still appear in a summary.
Arguments, proof eligibility, trust class, jobs, attempts, logs and notices
are omitted. Read the full run for those fields.

## Run detail

`GET /api/v1/runs/{run}/attempts` returns retry history as a cursor-paginated
`RunPage`, oldest first. Stable IDs and team-local numbers select the same
history. Each entry uses the shared public `RunDetail` projection, including
redacted inputs and current `inputs.lineage`. Invocation
metadata, execution seals, environment digests and checkout paths are omitted.
Every returned run must pass the caller's binding. A denied or invalid member
fails the response before any history is sent.
Equal creation timestamps sort by run number. Following cursors reads long
chains. Cycles cannot repeat entries or prevent traversal from finishing.

`RunPruner.DeleteRun` uses the authorized `DELETE /api/v1/runs/{run}` route.
It succeeds after an empty HTTP 204 acknowledgement, including log cleanup.
The client returns only an error. Deleting another member's run requires the
credential to carry `team.admin`. A credential with `runs.control` may delete
its own account's runs. Prune output identifies the selected run and
any structured failure. It does not report a removed-row count or replay state.
Cancel, retry and prune preserve numeric run selectors and stable IDs from flags
or stdin. The authenticated controller resolves them within the current team.

`GET /api/v1/runs/{run}` returns the shared run status object with `inputs`,
`jobs`, `attempts`, `logs` and `notices`. Job and attempt status excludes raw
declarations, holder identities and capability prefixes. Log subjects preserve
the distinction between job attempts and trigger, plan or eval work.

Inputs always use the display projection. Secret argument values are redacted.
Missing or invalid classification redacts every value, including on finished
runs. The `include` query cannot reveal secrets or select an execution view.
Members need `runs.read`. Bound claims need `source.read` or `trigger.host`
for that run. Missing or dead credentials receive `401`; live credentials
without the required authority receive `403`.

The controller requires its shared verifier and a complete status-read adapter.
An absent adapter returns `policy_missing`. It never fills missing history with
invented attempts or returns a partial status response after a read error.

## Launcher reconciliation

`POST /api/v1/launcher/sync` accepts `LauncherSyncRequest`. Each observation
carries `award: {kind, id, holder, generation}`, reservation/rejection flags and
startup state; execution activations carry the reserved `node_uid`, reservation
ID and granted capacity class alongside their matching observation. The award
generation identifies the unit award, including an eval's own lease. It does not
replace that eval's source generation. The server compares observations with
this launcher's stored awards.

The default store adapter reads ancestry, current claims and execution inputs in
one snapshot. It checks the root and service identity, holder, generation,
expiry and cancellation. Eval awards also require unresolved source expansion,
and for a controller-dispatched run, that the controller still owns the run.
Exchange preserves the original award shown by synchronization. Sync never
mints claims or returns bearer material, while it does persist execution
activation host seals (`node:<node_uid>`) and capacity grants, renew
preparation leases (`preparing`), and fail rejected or unconfigured/unavailable
capacity observations (`rejected`, `capacity`).

The response contains held `awards` without bearer material, a `retired` list of
ended or unowned fences, optional `deferred` fences when a stored record cannot
be validated, and optional `prepared` lease receipts. A launcher sending
activations may opt in to compact activation decisions with a single
`X-Sparkwing-Launcher-Sync-Format: activation-v1` request header; absent,
unknown, repeated or ambiguous header values keep the legacy response. When
opted in, a validated live Cloud work-node award matched to a request activation
with the Cloud executor class, sealed `node:<node_uid>` execution host, positive
committed resources and nonzero lease expiry is returned exclusively in
`activated_v1` instead of `awards`, carrying only its fence, binding metadata,
deadlines, live lease expiry and committed `cloud_resources`. Unactivated
siblings, plan and eval units, and non-eligible awards remain in `awards`, and
`awards` and `retired` remain required arrays.

Compact `activated_v1` items are decoded as closed records; unexpected fields,
unsolicited compact entries, binding or deadline drift, invalid resources or
cross-collection contradictions fail as `protocol_error` with no repeat POST.
A failed transport, decode or validation returns no partial sync result. Native
Kubernetes adoption and teardown still require execution evidence.

## Logs and stored data

Run logs use `GET /api/v1/runs/{run}/logs`. Job reads, streams and completeness
use `/api/v1/runs/{run}/jobs/{job}/logs`, `/logs/stream` and
`/logs/completeness`. Job segment and manifest writes use the matching
`/log-segments` and `/log-manifest` routes. A commit verifies the stored objects it
records; the final commit's `manifest` names the manifest's stored `size` and
`digest`, and a mismatch answers `integrity_failure`. Log subjects distinguish job attempts
from trigger, plan and eval units. A final log-tail exception cannot reopen work
or write another attempt's logs.

JSON log pages set `complete=true` once terminal execution and all available
segments have been observed. Missing output is reported separately in the optional
`incomplete` list, with `subject` and `reason` for each affected stream. An abandoned
writer reports `writer_lost` after the final-tail grace, even before maintenance
persists its incomplete seal. Retained bytes and continuation cursors remain readable;
known incompleteness does not return HTTP 409 or 500. Pages with `truncated=true`
still require immediate continuation reads.

An interrupted or incomplete observation remains visible independently of the
recorded run verdict. The CLI returns exit 3 when it cannot establish a complete
observation, and exit 4 when the controller refuses the read (`not_found`,
`unauthenticated`, `forbidden`), which retrying cannot change. See
[Observability](observability.md).

Blob transfers and logical memo/depcache records use the authenticated `/data`
routes. Storage authorization rechecks the live capability, bound uploader and
persisted read edges. Object requests receive only signed transfer headers.
See [Direct data uploads](data-uploads.md).

## Data downloads

`POST /api/v1/data/download` takes `{"digest":"<sha256>"}`. It requires a
live data capability and a digest in that caller's read set. The controller
resolves the team, repository and ref from authenticated authority. A digest,
team query or object path grants no access by itself. Ordinary member and
machine tokens cannot download bytes without the required data authority.

The response contains `url`, `headers`, `sha256`, `size` and `expires`.
Send only the returned headers to the storage URL. The controller charges the
stored object size against the team's daily download cap before signing.
The URL names one immutable object and expires after 60 seconds. Revocation
stops new signing requests. Issued URLs remain valid until their expiry.
S3 and filesystem backends use the same authorization boundary.

`POST /api/v1/data/has-many` takes `{"digests":["<sha256>"],"deadline":"<RFC3339 timestamp>"}`
and returns `{"present":["<sha256>"]}`. Missing and unreadable digests are omitted.
An empty array returns an empty array. Duplicate digests appear once. The
required `deadline` bounds the query to the earlier of that timestamp and the
server's 30-second response window. Omitting it returns `400` after authentication. Expiry or
cancellation returns an error without partial presence results, including
when it happens during the final read. Presence checks transfer no object
bytes and consume no download allowance.

Both routes use the common error envelope. Missing or dead authority returns
`401`. Live authority without the required grant or read edge returns `403`.
An authorized missing blob returns `404` with `blob_missing`. A spent download
allowance returns `429` with `Retry-After`. Private backend errors return
`internal` without object keys or diagnostic text.

`GET /api/v1/services` announces the download route only when its authority,
read-set, metadata, signing and charging adapters are configured. Signed
URLs work through the backend selected by the controller. Cache grants and
`{kind,key}` download requests are removed. There is no cache-service fallback.
Logs use controller-proxied reads, separate from byte-storage downloads.

## Concurrency groups

`GET /api/v1/queue/groups/{group}` reads one concurrency group as `QueueGroup`,
with one-based waiter positions, under a live claim. No route acquires,
heartbeats, releases or cancels a group directly: every acquisition goes
through the admission owner.

## Version policy

A repository's exact SDK pin selects its verified engine. Once live-mode
Stripe is enabled, the controller supports requests emitted by each engine for twelve calendar
months after its release. Older engines continue until a signed security
revocation or minimum-version policy takes effect. Additive fields and codes
remain readable. Each selected engine owns its matching node protocol.
See [Versioning](versioning.md).

An applicable Go SDK replacement uses the installed CLI's engine and emits an
`engine_pin_disabled` notice. The pin retains the declared SDK version and the
`replacement` module selector. The accepted identity records the installed
executable's digest in `manifest_digest`, rather than a signed release manifest.
If the executing host has a different engine, `integrity_failure` names both
versions and executable digests. Route planning to that host with repository
runner requirements, or install the exact engine used for planning.

<!-- design:end -->

## Job output

`GET /api/v1/runs/{run}/jobs/{job}/output` returns `{"output": VALUE}` from the
job's committed output record. Members need `runs.read`. Execution credentials
need a current declared read relation. The child output path uses the creating
job's child relation. Missing or corrupt bytes fail the read.

Refunds are made in the Stripe dashboard. The controller learns of them only
through Stripe's refund webhooks, which reverse the refunded credits once.

## Cloud overflow controls

`GET /api/v1/overflow` returns the authenticated account's `monthly_minutes`,
`used_seconds` and UTC `period_start`. The default limit is null. `PUT` replaces
the saved limit with `{"monthly_minutes":N}` or removes it with
`{"monthly_minutes":null}`. A sealed `request.burst.overflow_minutes` can only
narrow that account limit. Team billing admission still applies. Self-hosted and
local capacity remains eligible when Cloud claims wait for budget.

`CreateRunRequest.local_secrets` carries requester-resolved values during intake.
`RenewalRequest.local_secrets` re-supplies them only through the live here owner,
including after controller restart. Other claimants cannot supply or replace values. The sealed request retains `local_secret_names`. Responses omit the
values. Secret release follows the existing live claim and declared-secret
checks and returns `masked:true`. Values remain in the intake controller's
memory and are removed on terminal completion, team deletion and owner lease
expiry. Reads recheck the sealed burst preference set. Values remain unavailable
until the here host restores them. Retry requires a fresh requester submission.

Latest pipeline observations use start time, creation time for unstarted runs,
run number and run ID, in descending order. Repeated `repo` query parameters on
`GET /api/v1/pipelines/{name}/latest` restrict exact repository display names.
These filters only narrow the caller's existing authorized candidate set.

## Wing status endpoint

`GET /api/status` returns the Wing status document for the authenticated team.
Use a member capability with `runs.read` in `Authorization: Bearer <token>`.
Hosted browser sessions and verified local peers use the same authorization as
other run reads. The local TCP dashboard requires its own dashboard session
bearer from `sparkwing dashboard open`. That session expires within 30 days and
is revoked on controller restart. A hosted member capability cannot bypass the
local dashboard login gate. Anonymous requests receive an authentication error. The public
`GET /api/v1/health` route remains a minimal liveness check.

```json
{
  "source": "sparkwing",
  "state": "fail",
  "summary": "1 failing, 0 warning, 3 ok checks",
  "url": "http://localhost:8080",
  "updatedAt": "2026-11-09T12:00:00Z",
  "items": [
    {
      "name": "acme/widgets / deploy",
      "state": "fail",
      "detail": "failed",
      "url": "http://localhost:8080/runs?run=example",
      "updatedAt": "2026-11-09T11:59:00Z"
    }
  ]
}
```

Both state fields use `ok`, `warn`, `fail`, or `unknown`. The document timestamp
is the evaluation time. Pipeline timestamps are completion times, or an empty
string for unfinished runs. Nonempty timestamps use RFC3339 in UTC. URLs use
the configured dashboard URL, or the request origin when none is configured.

Each repository/pipeline item represents its latest root run on the recorded
default branch. When no default branch is recorded, the branch is `main`.
Feature branches and child runs do not replace that result. A failed run is
`fail`, a successful retry is `warn`, and another success is `ok`. Cancelled
runs warn. Unfinished runs are `unknown` until they have waited or run for more
than 30 minutes, when they warn. Other outcomes are `unknown`.

Operational items report the reachable controller, the local admission daemon
when configured, the team's root runs waiting to start, and online team runners.
A nonempty queue warns. No online runners is `unknown`, or `warn` when work is
waiting. An absent daemon is `unknown`, and a daemon read failure is `fail`.
No active checks or external jobs are started. Raw errors and run inputs are
omitted. Responses use `Cache-Control: no-store`.

Items sort by name. At most 94 repository/pipeline results are returned, ordered
by repository key and pipeline before truncation. A coverage warning reports
truncation, keeping the entire document below 100 items. Empty history produces
an unknown pipelines item. Aggregate precedence is `fail`, `warn`, `unknown`,
then `ok`. The summary counts failing, warning and ok items.

Configure a Wing status consumer with `kind: wing-status` and target
`http://<dashboard-host>:<dashboard-port>/api/status`. Supply the bearer header
through the consumer's private credentials. A remote consumer needs a reachable
listener and dashboard URL. Consumers must preserve the run URL query to open
the selected run.
