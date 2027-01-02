# Store data persistence

## Schema and audit invariants

The baseline uses SQLite STRICT tables with INT, REAL, TEXT and BLOB declarations.
PostgreSQL uses BIGINT, DOUBLE PRECISION, TEXT and BYTEA. Both dialects enforce
claim and terminal tuples, one open attempt per node, nonnegative resource and
counter domains, boolean flags, and nonempty concurrency keys. Installations
are referenced with their tenant. Job receipts reference the exact attempt and
generation. Sessions, memberships and identities reference an existing account.
The schema counterexample suites exercise these rules against either dialect.
The baseline version is 60. Schema 60 adds `runs.code_name` and `runs.code_name_unknown`, the read copy of the
sealed code name that acceptance writes in the same update as the spec; a run that finishes unaccepted records a reason.
On SQLite, `idx_runs_code_name` covers both columns so the summary list reads indexes only. The sealed spec served over HTTP carries the measured build ID and build line (`code.measure`, `code.host`) beside the name; how a name is made is not part of the interface. Schema 59 indexes active pipeline runs by group and admission order. Schema 58 indexed the first machine capacity request per run. Local run retirement deletes its arrival record. Both dialects are translated from `schema.sql`.
Schema 55 records the source and lineage fields displayed in run listings.
Schema 56 indexes runner registrations and claimed evaluation leases. Schema 57
indexes the earlier of capability expiration and revocation in two orders. A
deadline-first lookup finds small batches. A prefix-first lookup can stop
after finding a full batch without reading credential payloads. The
blob digest and manifest digest indexes also cover the repository key used
to authorize shared uploads.
A fresh store gets the baseline whole. `schemaUpgrades` in `schema_upgrade.go`
lists the forward steps, each keyed by the version and baseline digest a release
recorded, and an older supported store takes every later step in the same open
transaction, under the migration advisory lock on PostgreSQL. Schema 30 is the
oldest accepted baseline. Schema 31 adds `local_machine_admission`, schema 32 adds
`local_run_secrets`, and schema 33 adds `local_runner_instances` with a unique
active instance per verified local peer root. Runner registration persists its
claim capability, process ID and birth identity, version and build identity.
Activation shares queue arbitration with claim awards, atomically draining the
previous instance before admitting the successor. Registered, draining and
stopped instances receive no new awards. Held award authority remains live
while an instance drains. Existing credential retention removes an instance
record when its ended claim capability is retired. Schema 34 adds
`idx_runs_live_children`, a partial index on pending and running child runs that
the parent-cancellation sweep reads instead of the whole run history. Schema 35
adds `github_actions_approvals` and `github_actions_dispatches`. Approval rows
bind a team repository, workflow ref and hosted image. A dispatch receipt binds
one job queue start and placement generation to its workflow revision and provider
run. Sending is persisted before HTTP. Expired sender leases become uncertain,
never another send. An operator retry invalidates the earlier receipt and records
an audit mutation before opening a new placement generation. Receipt credentials
have only node-claim authority and keep the original workload's provenance. Schema 36
adds direct team foreign keys to both Actions tables. SQLite copies all columns
inside the upgrade transaction because it cannot add foreign keys. PostgreSQL
adds the constraints in place. Schema 37 drops the unused team build-trust table. Schema 38 adds the private group-wait timestamp on jobs. Schema 39 adds
`run_event_subscriptions` and `run_event_deliveries`; deleting a run or a
subscription cascades to its deliveries, and operator key rotation re-seals
subscription signing secrets. Schema 40 adds `audit_privacy_migrations`, which
tracks the one-time scrub of retained OIDC audit text. Schema 41 changes no
tables; it fences older binaries from the sealed argument document format.
Schema 42 adds the inviting account's digest to `invitation_email_log`, with
its index. Schema 43 adds `idx_credit_charges_team_mode_amount` on
`credit_charges(team, payment_mode, amount_micro)` and the partial
`idx_billing_awards_unsettled` on `billing_awards(team)` for unsettled awards,
and drops `idx_credit_charges_team_amount`, which the first replaces. On
PostgreSQL the builds block writes to their tables and the drop blocks all
access to `credit_charges` until the upgrade commits. Schema 44 adds
`limit_events`, the log that windowed limits count (see "Windowed limits"),
copies the invitation email log into it and drops that table. Schema 45 adds
`idx_capabilities_recent_claim_observation` for claim placement. Schema 46 adds
`idx_runs_live`, a partial index on pending and running runs that controller
reconciliation, the reaper, the parent-cancellation sweep and execution
activity read each second instead of the whole run history. It also adds
`idx_runs_list_filter`, which the run-list page walks in number order to test
its status, SHA, parent and time filters without reading run rows; every column
it holds is bounded, so no admissible run exceeds a PostgreSQL index entry. It
drops `idx_runs_live_children`, which `idx_runs_live` replaces. Schema 47
projects the resolved options, guards, plan concurrency and default branch into
`runs.claim_spec_json`. Plan acceptance writes the projection with the seal
and the upgrade backfills it from decodable seals on unfinished runs. Schema 48
indexes the claim context references of jobs and triggers, the run list's
started-at order, and jobs with attention reasons or accepted expansions, and
rebuilds the pipeline and branch list indexes in started-at order. Schema 49 adds
partial indexes for due leases, live children and claim attention. SQLite also
indexes queue deadlines per run and maintains queue counts in the transactions
that change job state. The SQLite controller recounts on startup and logs any
correction. PostgreSQL computes the queue metric from the active job rows.
Schema 50 adds SQLite owner revision tables, scheduling indexes and triggers.
The upgrade initializes revisions for unfinished runs.
Schema 52 adds
`run_retirements`, the durable mark of each run retention has chosen to delete,
due by `idx_run_retirements_due`, and `run_pins`, the runs a person keeps. It
adds the partial indexes that let a run's deletion seek by run instead of
walking team history (`idx_runs_team_finished`, `idx_source_uploads_bound_run`,
`idx_blob_records_run`, `idx_blob_receipts_run`, `idx_cron_fires_run`,
`idx_nodes_requirements_ref`, `idx_triggers_requirements_ref`) and those the
keep rules read (`idx_runs_branch_finished`, `idx_runs_parent`,
`idx_runs_replay_of`). A mark is written under the run's row lock after every
keep rule is checked and is never cleared; from then on the run refuses
retries, pins, log writes and uploads, reads answer that it is being deleted,
and its log objects, jobs, events and row go in bounded steps (see
`run_retirement.go`).
The schema 35
digest remains a recognized upgrade
source. A step adds a
column at the end of its table so the upgraded schema matches a fresh one.
Other versions and digests are refused unchanged. Any reset must preserve secrets,
teams and memberships, tokens, runner registrations, GitHub App installations,
schedules, GitHub subscriptions and run event subscriptions. Billing records require separate review. There are
no down migrations.

`sparkwing_schema_version.baseline_digest` records SHA-256 of the neutral SQL
with LF line endings. Open refuses a differing digest at the same version with
the backup and reset remedy. A store without a digest must contain every table,
view and explicit index declared by the baseline before Open records its digest.
This legacy check compares names and types, not column definitions or constraints.

Payment-event grants require a team so the composite grant foreign key applies.
Standing requests carry neither decider nor decision time while open, and both
when approved or declined. Team deletion is done exactly when it has a finish
time. Billing award generations are positive, and every credit grant has a
nonempty reference.

Sessions and capabilities use their live credential and ancestry records for
authority. Unused generation columns and the insert-only `team_counters` table
are removed. Node retries and approvals use their execution specification and
approval records. GitHub subscriptions retain their active event filters.
`team_storage` keeps the billing cursor and update time. Retained inventory and
quota reservations own byte accounting.

Capacity profiles retain measured samples and predecessor estimates. Stored
pins, queue-wait samples, contention counters and demand floors are removed
because production never supplied those observations.

Step lifecycle timestamps use the store clock. Runner-reported start and finish
times remain in `source_started_at` and `source_finished_at` for display, with
nanosecond precision. They are observations and do not participate in lifecycle
CHECKs or recovery. A runner clock ahead of the controller cannot block closure.

Secret releases, source credential releases and privileged mutations append to
`audit_events` in the transaction that authorizes them. Audit rows retain plain
team and run identifiers because deleting a run, team or account must preserve
the facts. Audit rows are append-only against application code. Triggers reject
every UPDATE and permit DELETE only for rows older than the operator-set horizon.
PostgreSQL also rejects TRUNCATE. The same role owns the PostgreSQL tables and runs
the application, so a holder of the database credentials can disable these guards.
Separate owner and runtime roles are post-launch hardening. Local SQLite
append-only holds only against SQL the app issues. SQLite audit rows use
STRICT, WITHOUT ROWID so replacement cannot bypass their guarded primary key.
Every run deletion appends a `run.deleted` tombstone with a fresh identity,
including when a later run reuses the ID.

Human actors and account subjects use account IDs. Console authorization uses
the credential class and preserves the verified account subject through the
committing transaction. Non-account claimants are
identified by capability and holder digests, with no caller-selected actor name.
Source credential history retains its owner account ID separately from the actor.
System actors use fixed enums permitted by each payload kind. Invitation
subjects use invitation IDs. One audit writer accepts a closed, typed payload
for each kind. Payloads contain identifiers, enums, digests and generated
receipt IDs. Retained caller names and grant keys use digests. Free-form reasons
and messages are excluded.
Readers render a missing account as "deleted account" without rewriting history.
The account and operational records own personal details and deletion of them.

The operator storage settings API exposes `audit_retention_days`, stored as
`operator.audit_retention_days`. The default is 400 days. A zero or omitted write
restores that default. Positive values set the horizon. The existing
controller maintenance pass prunes expired audit rows in bounded batches,
including facts for deleted teams. It uses the same database-clock cutoff as the
SQL guards. The database stamps `recorded_at` at insertion, and that timestamp
controls retention. A caller cannot set it. The separate `ts` occurrence time
remains available for display, so a backdated occurrence cannot shorten retention.
All UPDATEs remain refused, including changes to expired rows.

`team_first_success` records the team's first successful run in the
same transaction as its completion and audit fact. It has no run foreign key,
so run deletion and audit expiry cannot make a later success the first.

Editors may delete only runs they submitted. Owners may delete any run in their team.

`Tenant.BusinessEvents` reads bounded pages in descending timestamp and ID order.
Its cursor is the last event ID from the preceding page and stays within the
selected team and kind. The operator team view returns 50 events and a
`next_cursor` when older events remain. Passing it as `cursor` continues the view.


Record writes, reads and memo copies call `blob.RecordNamespace` and
`blob.AuthorizeEdge` directly. The store's rule adapter and permissive test
implementation are removed. Store tests use the shared rules with valid sealed
refs and memo hashes. The tests keep a manifest-reader fake for byte I/O.

`WithPolicies` supplies verified manifests through `Policies.ResultBlobs` to tenant record commits,
lookups, memo copies and terminal result attachment. `BlobRecords` uses that
configured reader when its caller omits one. The controller's `WithDataObjects`
installs it before sharing the store. Physical manifest corruption refuses a
required record read and a terminal attachment. Memo and depcache distinguish cache absence from authorization or fence refusal.
A refusal stays an error even when joined with missing or corrupt cache data.
Memo publication stages a producer-owned record. Only successful settlement makes
it reusable in that transaction. Unsuccessful settlement removes staged records.
A rolled-back report cannot publish a reusable result.

`Tenant.StorageStanding` reads policy, retained events, unique blobs, tagged log
bytes and live upload holds in one snapshot. It shares the blob/log inventory
reader with storage billing. Committed and aborted tickets contribute no holds.
Expired holds disappear from the report without a maintenance write. Historical
usage, raw storage counters and other tenants cannot change retained byte totals.
Corrupt inventory or an overflowing total returns an error and no partial report.
The controller's team storage report consumes this snapshot.

The event writer allocates its next sequence and charges retained bytes in
`run_event_counters` in the same transaction as the event insert. A run
without a counter row has zero events and creates the row on its first append.
Schema 51 moved these counters off the run row; the old columns on `runs`
supply only the upgrade backfill. Event caps, retained storage and retention
read the counter table. Deleting a run cascades to its counter.

Every write that grows a team's stored data passes one storage rule,
`admitStorageGrowthTx`, in the write's own transaction: run events
(`appendEventTx`, so `Tenant.AppendEvent` and every state transition), blob and
source upload reservations and tagged log segments (see
[log slot accounting](#log-slot-accounting)). It refuses a held team,
growth past the free storage allowance on an empty balance while storage is
priced, and growth past the team's tier quota (monthly bytes, per-run bytes and
objects), then counts the growth so a refused write records nothing. A run's
own state events are counted but never refused, so a run past its limit can
still finish. Sparkwing Cloud's store applies the automatic free or paid tier to
teams without an explicit quota and prices storage at the published rate by
default. One default free allowance, 1 GiB, serves billing, admission and the
console. The free-tier slot table, its idle release, `AppendEventCharged` and
the per-store free shares are removed.

### Log slot accounting

This is the one rule for counting tagged log bytes. A log slot (stream and
index; index 0 is the final manifest) passes the storage rule when it is first
signed ([`Tenant.OpenLogSlot`](controller_reporting.go)) as one object of its
run's object limit, and its signed size and object key are fixed then. Later
signings and commits use the stored key and never compute another. That size counts as retained, committed or not, until Sparkwing
itself deletes the object. Commit never lowers it: a segment larger than its
slot is refused, the final commit only marks the manifest slot committed, and
signing a committed slot again reports it committed. Accounting is retired
only after Sparkwing deletes the object, in that order: the maintenance pass
([`Operator.DeleteExpiredLogObjects`](log_expiry.go)) deletes each object whose
slot was signed longer ago than the stream's log class and then drops the slot,
keeping it counted when the delete fails. Run retention keeps a run while it
has slots, so cascading run deletion never drops a counted slot. A bucket
lifecycle rule is a backstop set longer than the class; Sparkwing never infers
that one deleted an object. Overcounting happens only when a client signs for
more bytes than it uploads.

A slot's upload authority has one fixed lifetime: it ends at first signing plus
`limits.LogUploadURLTTL` (fifteen minutes). Filesystem upload signing reads
the same store-authoritative clock through `Store.LogUploadNow`, including
the store clock floor, and retains the strict lifetime ceiling.
Re-signing returns a URL with that
same absolute expiry and is refused (`409`) after it unless the slot is
committed, which still reports committed. Expiry never retires a slot before
its deadline, and explicit run deletion is refused (`409`, "this run's logs are
still uploading; try again after <time>") while any of the run's slot deadlines
is in the future, so no live URL can store an object after its slot stops
counting. Otherwise explicit run deletion checks the run is
deletable, deletes its log objects, then deletes the records, so the slots
cascade only after their objects are gone; a failed object delete refuses the
deletion and keeps the run, its slots and their counted bytes. Team deletion
deletes the team's objects before its rows in the same way.

Download accounting uses `Tenant.ChargeDownload`. The raw Store method is
removed. The request accepts the existing cap policy, with no team or caller
clock. The tenant owns the team and the store owns time.
The shared download quota row serializes admission. Admission and the day's
usage report commit together. Midnight resets admission but retains the earlier
day's report. The download that crosses a cap finishes, and bytes
already delivered can still be recorded. A zero-byte check records no bytes.
Overflow and write failures roll the entire charge back.

The controller's signed downloads and delivered-byte middleware use the tenant
method. Log and live-log reads stay exempt. The SQLite acceptance proof races
real charges through independent clients and checks the exhausted cap after
reopening.
The signed-data capability adapter and native PostgreSQL path remain integration
work.

Egress writes use `Tenant.AddUsage` with the authenticated team and UTC day. The controller records actual successful-response bytes
when the request ends, including partial writes and requests whose context was
cancelled. An absent in-memory meter still records tenant usage. Logs consume
egress bytes while remaining exempt from download caps. A failed write is logged
as an error. Process termination before a request ends can lose its egress sample.

`Tenant.EgressUsage` sums a team's daily rows for one UTC day or month.
`Operator.EgressUsageAcrossTeams` supplies team aggregates for alarm restoration.
Neither report exposes principal identities. `Operator.PruneEgressUsage` preserves
thirteen months under the store clock. The raw Store high-water-mark writer,
reader, separate prune and controller timer flush
are removed. Deleting an account leaves tenant egress counters unchanged.

`Store.StorageStandingFor`, `Store.TeamStorage`, `TeamStorageUsage` and
`Store.ReconcileFreeEventBytes` are removed. Run deletion releases retained event bytes without a repair pass. The
financial storage usage counters survive deletion and remain separate.
`Store.ReleaseExpiredStorage` and its separate cross-team scan are removed.
Final upload expiry uses quota admission and blob maintenance. Empty
uploads reserve object capacity too, and expired tickets cannot commit.

The raw paid-credit grant path is removed. `Tenant.GrantCredits` is removed.
`Tenant.RecordCreditGrant` accepts free grants and bounded negative corrections
of those grants. Payment reversals use verified provider settlement or the
authorized console refund transaction.
Paid checkout credit uses `Store.SettlePayment`, which derives the team and
amount from the committed checkout. Actionable fraud warnings refuse
unprotected payments before a grant commits. A protected same-payment warning
preserves the credit under its hold. The verified event receipt commits with
settlement.

The service-token storage and download counter routes are removed.
`Store.RenewStorage` and its rolling block replay helpers are removed with them.
Final upload tickets retain atomic reserve, verified commit, abort and replay.
Legacy direct uploads and node logs still use the internal raw reservation code.
Their consumer cutovers and old cache RPC client removal remain open.

`Operator.ConfigureDeployment` persists checked JSON in the final settings table. Negative
values and sealed rows refuse updates. The policy survives reopening, and an
unreadable slot source cannot open the controller's signup gate.

Financial writes use the same transaction as the state change that caused them.
Unpriced work is refused by the claim transaction without changing the job,
attempts, events or ledger. The unused `Tenant.FailNodeForUnpricedClass` writer,
its unfenced cancellation helper and its separate event kind are removed.
Terminal reports use `Tenant.TransitionNode` and its current claim fence.
Balances use `Tenant.CreditBalanceMicro`. Billing state and grant history use
`Tenant.CreditState` and `Tenant.ListCreditGrants`. Their raw Store twins are removed. Burn windows use
the store clock and include charges at the window's lower boundary.
`Tenant.ListCreditCharges` reads the final `capability_prefix` column into
`CreditCharge.TokenPrefix`. Both history methods return the selected tenant
on every row and preserve ledger metadata after run retention. Equal timestamps
sort by descending row ID. Default and maximum history sizes are unchanged.
`Tenant.CreditUsageByRun` nets reservation, usage and refund rows by run. Storage
and runless charges affect the balance but stay outside this report. Per-run
usage survives operational run retention and reopening.
`Operator.CreditLedgerTotals` reads deployment-wide grants and charges in one
snapshot. Open metered awards exclude their refundable seconds using C2's
calculator and immutable intervals. It uses the same calculator as
unit renewal and settlement. The raw Store method is removed. A report cannot
advance charged checkpoints,
close intervals or write settlement. It counts no storage seconds and consults
no node, trigger or current credential rows. Settled and unmetered awards need
no calculator call. C2's production calculator is the default.
Open intervals stop at `charged_through` in reports. Closed intervals use their
persisted finish time. This keeps a late disruption from refunding time that a
report counted only because the reaper had not run yet.
Grant requests use `Tenant.RecordCreditGrant`. Its raw Store twin is removed.
Deployment price and policy reads use `Operator.CreditSettings` and
`Operator.CreditRateTable`. Warm capacity policy lives only in
`warm_pool_settings`; a leftover `warm_cpu_class_cores` settings row is inert.
Billing-policy writes use `Operator.SetCreditSettings`. Once a table is stored,
change prices through `CreditSettingsUpdate.RateTable`. A scalar update is
refused before any sibling settings change. An absent table derives the default
ladder from the scalar rate. The separate `SetOperatorCreditSettings` writer
and the reader override for older binaries are removed.
`Store.GrantCredits`, `Store.ListCreditCharges` and `Store.AppendEventOnce` are
removed too. Each caller must select a Tenant for its grants, charge history
and idempotent events.
The separate `SetCreditRateTable` wrapper is removed.
`recordBillingAwardTx` stores immutable provenance and a reservation charge. The
charge snapshots the CPU class and rate. Its caller must pass
server-derived authority, pricing and reservation size after taking claim locks.
A capability prefix belongs to one reservation. Identical award replay writes
nothing, and conflicting provenance or pricing fails.

Schema baseline 28 records Cloud placement facts in `cloud_job_capacity`, keyed
by `(team, reservation_id)` and joined to `billing_awards` for the run, job,
unit kind and generation. Each Cloud award inserts `requested_class` and
`claimed_at` from its committed billing class and the store clock. Class names
are the Cloud catalog labels (`sparkwing-2cpu`, `sparkwing-4cpu`, and similar).
A capacity-demand observation sets `waited_for_fresh_node` permanently for
that award; activation may also set it. A later warm placement cannot erase a
recorded cold wait. Authenticated activation records `granted_class`, which
must equal the requested class or its next catalog size. The requested billing
class remains unchanged. A granted class cannot change on reconciliation.

`started_at` and `claim_to_start_ns` stay NULL during capacity waiting and
Job publication. The first executing Pod renewal opens its compute interval
and fills these fields from the store clock. `claim_to_start_ns` is the elapsed
nanoseconds since the persisted claim, including provisioning, image pulls and
runner preparation. Later renewals and resumptions preserve the first start.
Unstarted awards keep NULL latency. These operational facts survive run
retention, and team deletion removes them.

The unsealed operator setting `cloud_upsize_enabled` holds a JSON boolean and
defaults to `true` when absent. `Operator.WriteCloudUpsizeEnabled` requires live
operator limits authority; claims and launcher sync return its current value
as `cloud_upsize_enabled`. Turning it off refuses new next-size grants while
preserving committed placements. Corrupt values fail the settings read.

`startBillableIntervalTx` and `finishBillableIntervalTx` delimit compute. An
executing claimant opens at award. A launcher reservation opens when execution
starts. Pauses close the current interval, and resuming uses a fresh interval
key. A partial unique index on `(team, reservation_id)` permits one open
interval per award. The award-locked overlap check also prevents historical
overlap. Customer-runner waits therefore have no interval. Application retries keep
the reservation and use separate interval keys.

`chargeBillingAwardTx` charges new elapsed compute during renewal without
closing the interval. `settleBillingAwardTx` closes open intervals and settles
once. A reaper passes the persisted lease lapse. Metered settlement calls C2's `SettleBilling`
for per-unit minimums and elapsed seconds. Unmetered checkpoint and final
settlement return zero cost without invoking a calculator or writing a charge.
Final settlement still closes the immutable award, and exact replay returns
that zero result after claimant pruning. Settlement reads the award and ledger,
so deleting a run or revoking its claimant cannot change its payer or rate.
Refunds retain the reservation's spend day. Callers keep renewal,
transition and accounting in one transaction. They apply the existing spend
policy to the resulting balance. A pause cannot precede the interval's last
charged checkpoint.

Transaction time never moves backward within a store instance. On open, both
SQLite and PostgreSQL restore its floor from unsettled awards and their latest
charged or finished compute. A backward wall-clock step therefore cannot place
a generated checkpoint before its award or rewind billed compute after restart.
The floor does not reconstruct unrecorded elapsed time. Explicit checkpoints
outside the award-to-current-time range remain invalid, and reapers still use
the persisted lease lapse.

The unused expired-claim settlement adapter is removed. Reapers must use the
immutable award and interval helpers in their state transaction. Generated
SQLite tests settle through an earlier persisted lapse after database reopening,
race two settlement connections, and replay the committed result. The original
rate, CPU class and refund day survive claimant pruning and pricing
changes. C2 calculation is a contract fake in these tests. Claim/start/reaper
wiring and native execution remain integration obligations.

`SettlePayment` resolves the team and credit amount from a committed checkout.
Provider mode, event identity, signed amount, currency and payment identity must
match. The ledger lock serializes payment grants with reservations. A provider
payment cannot fund another checkout, including one belonging to another team.
Checkout creation snapshots the configured payment mode, USD cents and credits.
Until the provider session is attached, the checkout ID occupies the required
session column. Settlement refuses that pending identity. Attachment is immutable,
and abort closes only an unattached checkout. Financial checkout rows survive
later checkout creation and abort. Settlement records each checkout transition
once and clears exhaustion only when the resulting balance is positive. Audit
failure rolls the financial result back.

`ReserveBlobUpload` binds the upload ticket, tagged uploader, size, digest,
provenance, sealed ref and quota reservation in one transaction. The adapter
chooses a ticket ID within its authenticated idempotency scope. That ID is one
ASCII letter/digit/underscore/hyphen path segment. Staging keys are
`teams/<team>/pending/<ticket>`. Immutable keys are `teams/<team>/cas/<digest>`.
Replays must retain every immutable fact, including expiry. A released ticket
cannot reopen. The internal quota reservation ID is `upload:<ticket>`.

`LookupBlobUpload` rechecks the exact uploader and live authority before physical
publication. The backend must verify size and SHA-256 and finish `CommitObject`
before passing server-observed bytes to `CommitBlobUpload`. The commit request's
An existing CAS object alone cannot establish upload authority. Commit checks
the ticket and authority again, then records existence, the exact receipt, ticket
completion, quota settlement and usage in one transaction. A job
receipt retains team, run, job, attempt, generation and capability. Owner and
publication identities remain tagged.

The owner-receipt SQLite acceptance proof uploads through trigger and plan
awards before jobs exist. It checks refused verification, exact receipt replay,
reopening and refusal to transfer the receipt or ticket to a job in the same run.
Its awards and physical verification are contract fixtures. Eval upload tests
also check the source attempt and unit generation independently, using explicit
fake write authority. Issued eval awards retain their read-only data grant.
Signed transfers and EOF verification remain physical-backend integration work.

Attempt-scoped publication requires an imported terminal attempt with a persisted
finish time. Reservation, lookup, commit, abort, data checks and log commits use
the same authority resolver. An unfinished row cannot authorize those operations,
even if the publisher holds a ticket reserved before that row changed. Run-scoped
publication uploads retain their separate identity.

Only a new blob counts bytes and an object. A readable duplicate reserves zero
additional bytes, so it can be uploaded at the quota ceiling. Unreadable bytes
still require a full reservation, which prevents a quota-based existence oracle.
Commit rechecks whether it inserted new content before consuming the reservation.
Deduplicated and empty uploads still commit their reservations. Exact replay
requires the original receipt and size and remains valid after ticket expiry.
`AbortBlobUpload` releases only an uncommitted reservation. Abort replay and an
abort following commit preserve the receipt. The tombstone-mark phase
releases expired ticket reservations, including those orphaned by run deletion.

`BlobRecords(manifestReader)` provides the `blob.RecordStore` contract. The
manifest reader verifies bytes before decoding paths, modes and sizes. SQL stores
the member reachability graph. Every member still needs existence and reference
authority inside the record transaction. The shared blob package owns namespace
encoding and the pure edge rule. The direct `Tenant` record methods use those
same rules and have no manifest reader. Manifest operations through them fail
until the caller uses the configured record store.

Record commits return UTC expiry instants and zero values for unset optional
expiry and manifest fields. Equivalent metadata replays after reopening, including
an expiry expressed in another timezone. Changing the expiry instant still
conflicts with an immutable output or manifest record.

`WithPolicies` configures `Policies.ResultBlobs` during store construction before the
store is shared. The result transaction verifies each output or manifest key
against the current tenant, run, job, attempt and generation. It reads existing
records, verified manifest members, reference authority and existence through
that transaction. An absent, expired, corrupt or mismatched record prevents
attempt closure, terminal state and the result event from committing. The event
retains the verified record keys. Attachment requires `data.write` and rechecks
authority after manifest I/O. It leaves commit and rollback to the state owner.

The record naming conventions are:

- `blob.ResultRecordKey` names output and manifest records for one destination attempt.
  The namespace includes the run, attempt and generation. Its name is `result`.
- Memo records use the repository, verified or manual ref, pipeline, job and hash.
  The name is `output` when the primary digest is the typed output. An optional
  manifest belongs in that same record. A manifest-only memo uses the name
  `manifest` and sets both digest fields to the manifest digest.
- Depcache records use repository, ref and cache key in the scope, with the cache
  name in `RecordKey.Name`. Pipeline and job are empty because this namespace is
  shared within the authorized repository/ref.

Memo reads and writes require memoization in the accepted job declaration.
Record lookup checks authority over the named record before checking its bytes.
Read access to the same digest through another record grants no metadata access.
Memo copies preserve source provenance while assigning operational ownership to
the destination. Both result records commit together. Memo failures become
misses and depcache failures become cold restores for missing or corrupt bytes
and exhausted budgets. Required output reads fail. Default-branch fallback needs
verified source facts and a permitted ref in the capability's data scope. A typed
repository or ref cannot widen that scope.

`ReadableBlobs` and `CheckDataAccess` use the current receipt and read set. An
unrelated job in the same run cannot use another job's receipt. Dependencies,
generated groups and declared pinned pipeline references supply permitted edges.
Remote-cache capabilities expose only verified-default data and exclude binaries
and source bundles.

The owning store transaction also implements `CheckDataAccess`. Its checks see
that transaction's receipt, reference, revocation and holder changes and leave
commit or rollback to the caller. `Tenant` uses the same checks. Supplied
principal fields cannot widen persisted capability authority.

Record publication uses one transaction-local mutation owner for CommitRecord
and CopyMemo. Both prepare every namespace and verified manifest before the
owner takes the sorted blob locks. It checks existence, edge authority and
immutable destinations, then reloads current writer ancestry and holder authority
against the store clock. That final recheck is the mutation boundary. Only that
owner persists the complete record/member batch and clears its tombstones.
Commit or rollback remains with the caller. Failed commits return no record or
memo hit. Immutable replay retains its persisted metadata.

Lookups recheck live authority after verified manifest I/O. A read that crosses
the job lease, leaf capability or ancestor expiry returns no authorized result.
SQLite checks exercise both data binding rules through `Store.CheckBinding`
and through the transaction that owns receipt changes.

`ReadableBlobs` returns each readable digest once in request order, including
large requests. It checks the budget after its final read and returns an empty
presence result with `blob.ErrBudget` when the deadline has passed. The HTTP
route requires an explicit deadline after authentication. Its signer bounds
work by the earlier of that deadline and the server's 30-second write timeout,
then rechecks cancellation after its final metadata read before returning
any presence result.

`MarkBlobTombstones` and `CollectBlobTombstones` run in the controller's
maintenance pass. SQLite selects and marks each batch against the same live
reference graph in one write transaction, releasing the connection between
batches. PostgreSQL rechecks each candidate after acquiring its blob lock.
Record expiry and reachability GC replace `ExpiredOutputRuns`,
`ReleaseRunOutputs` and `ForgetRunOutputs`. The controller's output-key sweep
and its separate `output_runs` and `output_tombstones` bookkeeping are removed.
Copied output records keep their bytes and manifest members after the source
run is deleted. Collection removes the graph after its last record disappears.
Records and live receipts root the graph, including transitive manifest members.
Collection waits `limits.BlobGCGrace`, takes the same blob lock as writers,
rechecks reachability and sets the tombstone's `collecting_at` before it commits.
Immediately before each physical delete, a fresh transaction rechecks the same
collecting tombstone. It then calls `BlobDeleter`
outside any transaction and finally deletes the blob row under the blob lock,
matching the collection timestamp. A new upload, source upload or record clears
a plain tombstone through `clearBlobTombstoneTx`, which refuses a collecting one with a
conflict. A deletion failure or crash leaves the collecting tombstone, and the
next pass repeats the idempotent deletion. S3 uses the observed ETag as `If-Match` on delete.
Recoverable bytes can still be lost in a rare race, including identical S3
bytes with the same ETag. A referenced digest with missing bytes fails loudly.
A collecting digest that has gained a reference fails the pass loudly.

Attempt-start and owner-writer issuance transactions create their log streams.
Direct owner awards register immediately; bootstrap owner awards register atomically
with credential exchange. Requeued bootstrap generations that never exchanged cannot
write logs and have no stream. Exchanged generations remain visible and require a
final seal, including when empty. Explicitly returning an unstarted owner reservation
removes its empty stream only when no upload slot was signed. A stream with any
signed slot remains visible and requires a final seal. Publication
imports create their streams atomically too. `RecordSegments` appends and seals
existing streams, refusing a missing registration. `RecordSegments` and
`ReadLogSegments` accept tagged job or owner-unit subjects.
`Segment.Size` and `Offset` count decoded bytes. `StoredBytes` counts the
compressed object whose hash is `Digest`. Retained storage and billing count
stored bytes once. Cursors continue to count decoded bytes. Both lengths are
immutable on replay, and the proxied reader verifies both before returning bytes.
`LogSegmentObjectKey` is shared with signing so a commit cannot substitute an
object from another stream. Segments are contiguous and immutable. Final commits
seal even empty streams, and only identical final bodies replay. Final-tail grace
uses the persisted finish time and original writer. Application retries retain
the claim and advance the attempt ordinal, fencing the previous attempt's
writes immediately. Each new attempt uploads only to its own registered stream.
The current attempt accepts its original writer's final tail within its seal
grace after the job finishes. Authentication checks the current stream's seal.
Submission checks the named attempt against the current attempt, claim generation,
holder and credential. Every registered stream must seal successfully for a finished aggregate
to complete. Completed trigger, plan and eval units accept only their awarded
credential's logs before `LogSealGrace`
ends. The current unit generation and eval source generation must still match.
Credential ancestry stays live, and the allowance cannot renew or execute work.
Maintenance waits for that grace before sealing an unfinished owner stream as
incomplete. A reader with run-read authority can read historical
segments after the writer ends. Log incompleteness never changes the job result.
Segment replay counts retained bytes once. Refused content and byte-limit
violations preserve the committed inventory. Run deletion cascades streams and
segments. A later job finish cannot extend an attempt's persisted tail grace.
Generated tests check reads, segment commits, final seals and maintenance
on both sides of that grace boundary. A historical reader keeps the same bytes,
and maintenance preserves the job's successful result and finish time.
The unused raw `Store.RunFinished` pruning query is removed. Retention
and tagged-stream maintenance own log lifetime.

`SealAbandonedLogStreams` closes existing execution streams as incomplete. Finished job attempts keep their final tail grace through
its exact boundary. Completed trigger, plan and eval streams keep that final
tail window. Expired or replaced unit fences seal incomplete immediately.
Eval also checks the source generation. The bounded batch
locks runs before writing. Any error rolls
the batch back. Existing final seals remain immutable. Publication streams keep
their publisher's final-commit contract because publication has no lease.

The independent bucket-listing storage pass is removed with its mark/reconcile
APIs, raw download-day pruning, legacy receipt pruning and free-share log row
selection. The controller's maintenance timer runs final retention,
tagged-stream sealing, log expiry under [log slot accounting](#log-slot-accounting)
and committed-inventory billing. Physical bucket bytes cannot overwrite usage
counters or become retained billing facts.
Allowance-driven physical eviction still requires the final record/log adapter.

`Store.ReserveStorage`, `Store.CommitStorage`, their exported request/response
models and `DefaultStorageReservationTTL` are removed. Tenant blob tickets own
public reserve, verified commit and abort. The controller's log-retention probe
uses `StorageStanding` and slot availability without mutating storage rows.
Legacy direct-upload and node-log reservation writers are removed. The old segment-signing
client, upload wire types and unused engine-log wrapper are removed. Missing
authenticated bindings report an error while pod stdout remains available.
Production signing, verification and recording adapters remain with the controller,
and the host must supply the persisted subject binding. The remaining legacy scheduler and controller output readers still use the
output-reference model. Native host evaluation reads the committed result selector
through its storage binding.

The raw provider callback methods `Tenant.SaveCard`, `Tenant.HoldForDispute`,
`Operator.PaymentTeam`, `Operator.ReversePayment`, `Operator.RecordPaymentWarning`
and `Operator.ReportCardRefund` are removed. Their private transaction owners
retain the existing setup, refund, warning and dispute rules. Store tests supply
trusted fixture facts through test-only entry points. Those tests do not prove
provider verification. `SettlePayment` is the public verified-event boundary.
Its expanded event contract is implemented against the schema contract below.
Console hold and release operations keep their authenticated tenant handles.

`Store.SetTokenMetered`, `Store.TokenMetered` and `Store.FinalizeNodeCredits`
are removed. Awards and billable intervals own reservation, checkpoint and final
settlement. Nodes and triggers carry no legacy credit-window columns. Node price
and active compute usage project the immutable award ledger. Runner metering
operates on enrolled root capabilities.


Materialized results persist their exact output and manifest keys on the node.
`CopyMaterializedRecords` uses those selectors for retry and resume
sources, or the exact scoped memo record for a memo source. It verifies every
selected object and manifest member before copying. The records retain uploader,
provenance and ref facts while operational ownership moves to the destination run.
Their keys name the destination result sequence. They create no execution attempt.
Controller-owned retries materialize the committed successful selection before
releasing jobs. Copy authority comes from the controller's ownership and the
retry's sealed data scope; host-owned reconciliation uses its live data grant.

Copies, selectors, terminal state and the event share the reconciliation transaction.
A missing, expired or corrupt source rolls back to the materialization savepoint
and leaves the job available for execution. Authority refusals remain errors.
The final writer check runs after physical verification and before record mutation.
The configured manifest adapter must also verify selected blobs through
`VerifyBlob`. Missing verification fails closed.

`ExecutionJob` carries the committed selectors through the private controller API.
The native host consumes them for generator evaluation and reconstruction when a
storage binding is present. Trigger and plan owners read only selected terminal
records in their own run. Dependency and pinned-reference readers also require
the exact selector, including results that have no execution attempt. Another
record pointing to the same digest grants no metadata access.

The materialization proof uses the bound data controller for record lookup,
authorization, blob metadata, download charging and filesystem signing. Restoring
its copied output, manifest and independent artifact records the exact signed
byte total. It still uses an in-process controller adapter and transfer transport.
Data authority uses the controller's
default persisted resolver through `Tenant.ResolveBlobAuthority`. This resolver
checks tenant scope, live ancestry and the current uploader in its transaction.
Caller hints can only narrow the result. Failed resolution returns no authority.
The bound reader rechecks authority on each call, including after revocation.

`blob.RefScope.CapabilityScope` supplies the same trust-tagged ref for store and
controller checks. Manual refs compare as `manual:<ref>`. Verified refs compare
as the raw ref. Data bindings compare write grants, read grants and logical
lookup targets through that helper.

Coalesced source copies remain closed until their contract supplies persisted
read-edge authority. A source result and matching spec hash cannot grant that
read. The legacy waiter table cannot supply it because its final schema excludes
the coalesce policy.

The moved store boundary proofs now build their reference graphs through upload
and record commits. The retention proof materializes records through reconciliation,
finishes the destination to create its success pin, and keeps copied provenance
after source deletion. GC uses a controlled store clock across grace and takeover.
The ledger retention proof creates all financial-table rows through their mutation
owners, then verifies them unchanged after run retention and reopening. The signed
refund proof also joins C2 verification to settlement, using the schema fake below.
One controller is active per store: a PostgreSQL session advisory
lock and a write epoch fence every write, and SQLite stores are single-process. The
singleton maintenance leases (`leases`, their generations and the lease parameters
on maintenance calls), per-delivery GitHub inbox leases and the `replica_id`
usage columns are removed. Correctness inside the one controller still rests on
idempotent maintenance, transactional watermarks and the `crons.tick` window stamp
that stops a schedule window ticking twice. Controller-owned runs renew their
capacity and owner deadlines to one minute ahead on every reconciliation pass.


`payment_provider_settlement.go` dispatches verified card setup, refill,
refund, warning and dispute outcomes. Provider correlation and the payment mode
derive the payer. Settlement, ledger mutations and the event receipt commit
in one transaction.

`payment_refunds` retains refund, lost-dispute and warning reversal obligations
by payment mode, kind and provider object. A pending payment has no verified
paid outcome yet, even if a failed outcome closed its reservation. A refused
payment has a verified paid outcome but no grant. Settlement consumes pending
obligations atomically with its grant. Warning obligations use the immutable
protection snapshot. Replays share the same reversal reference and all reversals
are capped by the paid grant. Only refund-kind rows count as money returned by
Stripe when closing the card-refund queue.

Refill reservations persist amount and Stripe customer, never a card or email.
`EachDueRefill` authorizes each team's refill in its own transaction
immediately before that refill's checkout call, with one eligibility rule
(refills on, not blocked, no hold, within limits, balance below threshold) for
opening a reservation and for every retry of its fixed request under its id.
A reservation stays open until a signed outcome or a refusal closes it, a
recheck withdraws it, or it expires after 23 hours. `RecordRefillCharged`
records the payment intent from the checkout service's charged answer, and a
card payment's signed outcome finds its reservation by the refill id in the
payment's metadata and records the payment id if the answer did not; a
reservation funds at most one payment. Open reservations and every refill
payment count against refill limits, including refusals, refunds and a
withdrawn or expired reservation with a recorded payment; reservations closed
without a payment do not. A charge whose answer was lost has no payment until
its webhook, so a reservation withdrawn or expired in that window lets the
next refill pass a limit by that payment; an operator refunds it in Stripe.
Resolved outcomes enter their spending windows when recorded, so delayed
settlement cannot age a new charge out of its limits.
`credit_checkouts.refill_blocked` records an active failure independently of
its historical decline text. An accepted card save or successful Add funds
clears that marker in the same transaction. Settings changes leave it blocked.

`credit_checkouts.three_d_secure` stores the authentication result from the
first verified paid outcome, including a refused payment. The separate
`liability_shift` stores Sparkwing's protection decision: only `authenticated`
is protected. Missing, unknown and `attempt_acknowledged` results are
unprotected. Later deliveries cannot change either value. A fraud
warning keeps protected credit under a payment-specific team hold. Without
protection, it reverses the credit and queues a refund. Both paths hold only the
team the payment funded. Held credit cannot fund storage growth or retention.

The unused `ErrMeteredInProcessNodes`, `LiveLogOffsetHeader`,
`LiveLogAttemptHeader` and `LogWatchHeader` exports are removed. Tagged log
subjects and the unit-renewal wire own those concerns.

Global payer discovery uses the payment's mode-scoped checkout correlation
and checks it against any retained grant. Conflicting payer or provider facts
refuse settlement without changing financial state.

`Store.CommittedObject`, `Store.NodeOutputObject` and their legacy `Upload` model
are removed because the controller now reads committed blob records. Source-key
validation and the old local output writers remain until their W1/W3 callers
are retired.

`Store.CancelNodeForExhaustedCredits` and `Store.CancelNodeForComputeLimit`
are removed. Terminal failures use `Tenant.TransitionNode` with the live holder,
source attempt and structured result. The transition releases the claim and
capacity, closes compute, settles its immutable award and emits its event in one
transaction. Exact replay adds no charge or event. Transition timestamps come
from the store clock, so a caller cannot supply a stale cancellation timestamp.
This result path does not implement renewal-time exhaustion or grace policy.
The unused raw `Store.AccountEmail` read is also removed.

Blob and source upload reservations take the digest lock and clear its
tombstone. Expiry abandons one ticket per transaction, and source expiry deletes
staged bytes before a per-ticket transaction releases the ticket. Pending tickets
protect that tenant's digest until commit or abandonment. Abort and expiry
register possible copied bytes as a tombstoned blob before releasing quota. The
nullable `uploads.abandoned_at` records that handoff once, including tickets whose
expired quota was released by another admission. GC tolerates absent object bytes.
`DeleteExpiredBlobStaging` deletes the staging object of every committed or
abandoned blob ticket once `limits.BlobGCGrace` has passed since its expiry,
which also catches a commit whose immediate staging delete failed. It deletes
outside any transaction, then sets `uploads.staging_deleted_at` in its own
transaction. A failed delete leaves the column unset for the next pass.
Abandonment creates no receipt or successful-upload usage. Live tickets, receipts
and record graphs still protect a shared digest.

Every metered renewal charges usage and reserves the next slice under the team's
ledger lock. A funding refusal writes `billing_awards.stop_reason` and
`drain_deadline_at` (at most 60 seconds out) and cancels the metered job in the same
transaction. A Cloud renewal the requester's overflow allowance cannot extend
is not a funding refusal: it records the overflow reason with the drain at the
end of the award's prepaid time and cancels nothing; when that time runs out,
the reaper cancels the job with the recorded reason. A job stop leaves its owner orchestrating independent unmetered
jobs. An owner-unit stop cancels the whole run. Placing a dispute, warning or
operator hold records only the hold, whose `credit_freezes.drain_deadline_at`
is 60 seconds after it was placed; revoking standing records `billing_trust_at`,
which bounds the drain the same way. Neither touches active awards. The award's
next renewal is refused, and writes the stop with the earlier of its own 60-second drain
and that recorded deadline, then cancels. Releasing a hold never clears that
stop.
`leaseBoundTx` in `lease_bound.go` is
the only lease bound: every node, owner, eval and launcher-preparation lease is
the earliest of the default lease, the capability expiry, revocation and binding deadline,
each metered award's funded horizon and its durable drain deadline. A stopped,
unstarted award retains its drain after refunding the reservation. A refunded
award without a stop cannot renew. Launcher preparation returns the committed
expiry to its keeper, including capability bounds shorter than a slice.
An owner renewing active self-claimed jobs uses those jobs' authority bounds
and funded horizons. A stopped child retains its own bounded lease and no
longer constrains the owner's renewal or cancellation.
Stopping a metered trigger or plan writes whole-run cancellation in the same
transaction because its orchestrator has stopped. The reaper drains that run
and settles its awards without taking ownership of its graph. Stopped units
cannot requeue after funding returns or a hold is released.

The schema enforces one billing award per capability and per unit generation.
Refill settlement scopes its checkout and grant to the same team. Every new job attempt clears its job summary and annotations.

Upload tickets retain their run and job identifiers without cascading foreign
keys. They survive run deletion because upload expiry still needs the digest to
collect possible copied bytes and release every quota dimension.

## Device sign-in

`device_logins` is operator-owned: a row has no tenant until a direct account
session approves it. It keeps the SHA-256 digest of the device code, never the
code, and the typed user code, which is unique while the row lives. Approval
and denial are one conditional `UPDATE` from `pending`, and record the
approver's team, account, session hash and the exact grants shown. A poll reads
the row by digest, refuses expired, denied and redeemed rows, then slows a poll
inside the interval by five seconds (to at most a minute). An approved row turns
`redeemed` in the same transaction that hands it to the controller, which then
issues the credential through `Store.Issue` under the recorded session, so the
store's member and machine provisioning checks, and the session's liveness,
apply at redemption. Retention deletes expired rows; the session, account and
team foreign keys cascade.

## Sealed execution trust

`runs.request_json` holds the intake-sealed `Provenance`: `proven_repository`,
`verified_default_branch` and `source_credential_verified`. Constructors set the
first two facts. Only an intake GitHub compare check sets the third. Reads
validate the stored shape and never infer a missing proof from source metadata.
Retries and exact-revision children retain the seal. Other children lose proof.

Award issuance classifies cloud, self-hosted, personal or here execution once.
`Capability.Host` persists that classification, OIDC host facts and the cache
scope in `capabilities.authority_json`. The checked `host_kind` projection must
agree with the envelope. Delegates inherit the host unchanged. High-trust team
settings affect cache scope when the award is issued, not on later reads.

Claim SQL reads the sealed repository and default-branch facts. Personal and
here hosts cannot claim a proven run. Repository-scoped claimants require proof.
Secret and OIDC release check the same host boundary. Job source credentials
also require the sealed compare result. Latest pipeline references use the
verified default-branch fact and exclude publication, unless the sealed reference
declares `FromAnyRun`. The trust matrix covers each consumer on personal and
here hosts as well as shared and fresh hosts.

## Run-anywhere claim ranking

`SelectDispatch` seals controller dispatch for an executing run with no runner
selection or `pool=` requirement, on every controller. A
unit is ranked when its run is run anywhere and the unit's own requirements pin
no `pool=`, `name=` or `class=` term. Tiers come from the authenticated chain:
here (the personal machine sealed as `OriginMachine` from a verified proof),
personal, github-actions, self-hosted (including local queues) or cloud. An
empty ranking means first come, and an unset ranking means the default order.

`claimSQL` selects and rechecks every claimant through one SQL predicate: readiness,
grants, binding, repository scope, trust, selectors, reservation, exclusions,
placement and funding. Teams take turns by their last committed award ordinal;
arrival and stable unit identity break ties. Failed awards advance no ordinal.
There is no launcher scan frontier, demand hash or probing savepoint. Repository
routing identities are normalized by the source URL owner when intake writes the run.

`claim_contexts` groups work by immutable claim policy. Its hash covers the
request and provenance, resolved options and guards, job execution settings,
repository access, allowed pools and creator. Repository proof and verified
default-branch eligibility are part of the context, so asserted work cannot hide
a proven run behind the same context head. It omits seal timestamps and
unrelated jobs. Intake, plan acceptance and expansion insertion write context
references with their source rows. The context table stores only identity,
requirement set and unit kind; run policy remains on the run.

Label lookups select matching requirement sets. Each context then seeks one
ready head per unit kind through an index on team, requirement set, context,
arrival and identity. A batched proof uses the same eligibility and ranking
predicate to identify contexts held for a better shared claimant. Those routes
seek past the ranking window through the arrival index. Bound, personal and
Actions claimants cannot supply this shared proof because their eligibility can
depend on a particular run. Every selected head still passes the full predicate
and atomic award recheck. Context and requirement references prevent pruning
policy used by live work. Retention removes unused contexts before requirement
sets; tenant purge uses the same dependency order.

Inside the 5-second `limits.RankingWindow`, placement holds reserve unnamed work
for the best-ranked tier with a live claimant on the same team, matching labels
and a free slot in its latest poll. A busy or offline better tier causes no wait.
After the window, any eligible claimant may take it. SQL applies holds before
`LIMIT 1`, so a held prefix cannot hide eligible work. Explicit placement, burst
and `Prefers` holds remain. There are no ask rows, ask retention or post-window
grace period. Preference scoring is removed; fair share and arrival order select
between eligible jobs. Polls report free slots; an omitted count offers one slot,
and an explicit zero means busy. A held queue claim retries on the earliest
observed eligibility deadline or a committed write. The search uses the same
placement predicate to find hold lapses and checks the ordinary award fences
again on every retry.
`explainUnitEligibilityTx` supplies diagnostics for notices; it never selects
or awards work.

A personal machine takes only its owner's manual runs. `automatedLineageTx`
follows a retry or child run back to its original request and refuses any whose
origin is an App delivery or a schedule.

## Database observations

Completion readers capture one database time before opening their result cursor.
That time selects due rows and supplies every row's `ObservedAt`. The reader
closes its cursor before committing and issues no clock query while it is open.
Runner inventory and placement also capture their validation time before
opening the observation cursor. Future observations remain invalid, and stale
polls cannot hold placement for a preferred runner.

## SQLite connections

A file-backed WAL store uses one writer and two read-only connections.
One reader serves requests. Team and run routing lookups, bearer and session authentication and
binding checks, and run, owner, and node startup snapshots can read the last committed
state while a write is in flight. A snapshot that begins after a commit sees
that commit. Mutations check authority and fences in their write transaction.
Peer authentication can issue a credential, so it stays on the operational
connection. In-memory and rollback-journal SQLite use one connection.

A claim search uses the second reader, which opens on first use. This leaves
the request reader and the writer available for lease renewals and machine
admission. A claim releases its snapshot before the writer rechecks the
candidate.

Each snapshot releases its transaction before returning, and a held owner
request waits between snapshots.
SQLite still checkpoints automatically. A long read can delay WAL reuse, so
the WAL can grow until that read ends.

## Run revisions

SQLite stores keep one revision per run and one latest stamp per changed job.
Triggers advance the revision for job insertion, deletion, ordering and
changes to the scheduling row. Attempt insertion, deletion and generation
changes also advance it because the row projects the number of application
retries. The trigger definitions in `owner_snapshot_triggers.go` name the
columns that advance the revision. Node lease expiry, heartbeat, reporting
counters, run metadata and external placement inputs have separate lifetimes.

The owner snapshot reads the revision, job rows and placement in one
transaction. A job membership or ordering change invalidates earlier row
baselines. PostgreSQL serves full owner snapshots.

## Lock order

Every store transaction acquires locks in one global order and skips tiers it
does not use. A transaction never takes an earlier-tier lock after a later one,
never reads a row shared and later writes it, and performs no object-store,
GitHub or git I/O while it holds locks. Sets such as ancestry, batches and
migration destinations are discovered without locks, locked complete in this
order, then reread and validated.

`lock_order.go` owns financial team and ledger acquisition. Every affected team
is locked before any ledger. A warning locks only the team its payment funded.
A shared team lock cannot be upgraded, and a new team cannot be added after a
ledger lock. Payment callbacks revalidate their discovered teams after taking
the payment identity lock. A changed binding restarts the transaction.
Concurrency maintenance takes the same team locks before capacity entries
because its funding checks acquire the ledger.
Owner claims and reapers use the same helper to lock the team before trigger or
evaluation rows. Raw owner-row locks are confined to `lock_order.go` by the guard. Work locks
reuse their transaction's held keys. New work locks after the ledger are refused.
Node claims lock the controller's complete capacity work set before award billing
locks the ledger, including sibling plan holders and waiters.
Snapshot reads neither acquire team or work locks nor register writer lock
bookkeeping. Global launcher snapshots may visit teams in observation or
capability order without imposing the writer's sorted acquisition order.
Warnings record financial holds and drain deadlines without touching work.

An internal Cloud launcher synchronization failure records a safe diagnostic in
`runs.error` for its live pending plan awards. Existing execution errors are
preserved. Run transitions and owner requeue clear the diagnostic when work
resumes. A healthy launcher poll performs no diagnostic write.

`lock_order.go` defines the canonical tiers and comparator. Authority and unit
batch locking use it. The acquisition-sequence test checks actual SQL against
that order with shuffled authority and unit inputs.

1. Global advisories, in fixed order: settings, compute and free
   tier, bootstrap and service enrollment, capacity admission.
2. The controller epoch fence.
3. Settings and signup gate rows.
4. Teams, sorted. Financial writers take `FOR UPDATE` before any ledger lock.
5. Accounts, sorted.
6. Memberships.
7. The complete authority set, deepest first, then by kind and key at equal
   depth. A delegated session precedes its capability parent. Authority
   resolution reads leaf to root, so writers lock leaf to root too.
   `lockAuthorityTx` takes registered claimants and
   observation targets `FOR NO KEY UPDATE` on first access and the rest shared.
   A locked resolution validates the chain without locks, locks the set derived
   from that read, then reads and verifies each ancestor once under the locks.
   A changed set restarts the transaction, and no read from that verification is
   kept. The verified ancestors serve later resolutions in the same transaction
   until it writes, including any query with `RETURNING` in any letter case;
   they never stand in for a lock it does not hold. A read snapshot reuses each
   ancestor it verified for every later resolution in that snapshot. A session
   is kept per child team and member-token status, so two children that differ
   in either read the same session twice. Authority and membership locks
   after a ledger lock are refused, as team locks are.
8. GitHub installations.
9. Subscriptions, automation, bindings, pool rules, secrets and credentials.
10. Schedules, then the intake advisory.
11. Trigger and eval owner rows (triggers, then evals).
12. All runs, sorted, `FOR NO KEY UPDATE` on first access.
13. All nodes, sorted. `lockUnitsTx` takes 11 to 13 for every award load.
14. Concurrency entries sorted by `(team,key)`, then holders, then waiters.
15. Upload and source-upload tickets.
16. Blob digest advisories, sorted and deduplicated.
17. Quota dimensions: monthly bytes, run bytes, run objects; admission before
    reservation within each dimension.
18. Credit ledgers, sorted by team.
19. Billing awards, intervals, payment rows and storage counters.
20. Windowed limit key advisories, then records, manifests, logs, events,
    effects and invitations.

Hot transaction families:

| Family | Order |
|---|---|
| Claim, self-claim, reconcile | controller epoch (shared), authority set, owner, run, node, billing |
| Renewal | controller epoch (shared), authority set, owner, run, node, entries, billing |
| Exchange | bootstrap authority at write strength, owner, run, node |
| Launcher preparation | controller epoch (shared), launcher, bootstrap and current unit authority, all owners, all runs, all nodes |
| Release and reporting | authority, owner, run, node, attempt and metadata rows |
| GitHub source release | installation, then subscription |
| Blob and source upload | authority, ticket, digest advisory, quota |
| Blob collection | digest advisory; deletion runs between transactions |

Launcher preparation and rejection discover bootstrap and current unit
capability prefixes before authority locking. After locking the units, they
reread that set. A changed set rolls back the transaction and restarts discovery.

Justified exceptions:

- The waiting-node attention sweep takes the epoch fence, reads runs without
  row locks, and locks eligible nodes in work-key order. It caps transactions
  at 200 nodes and uses `NOWAIT` so a batch can release its locks before
  subdivision. Only a one-node write can wait for a node lock.
- A concurrency-maintenance entry lock followed by an implicit run key-share is
  compatible with renewal's run `NO KEY UPDATE`.
- A Cloud service claimant has no tenant. Its authority can precede the selected
  team because global service authority mutations do not wait for tenant rows.
- GitHub source release locks its installation after work rows. No transaction
  holds an installation and then waits on work.

`inTx` reruns its whole function in a fresh transaction when PostgreSQL reports
a deadlock (`40P01`) or serialization failure (`40001`): at most five attempts,
with full-jitter backoff starting at 10 ms and capped at 250 ms. A function
passed to `inTx` resets any state it shares with its caller on each attempt and
performs no external I/O, and callbacks it invokes must tolerate a rerun.
These admin bodies perform SQL mutations only. Each attempt rebuilds its result,
including returned revocations, deletion counts and console approval batches.
Console callbacks recheck live operator policy on each attempt. Transaction-local
secret cleanup runs after commit. Sign-in retains its separate retry for uniqueness,
slug and changed-identity conflicts. The controller acquires a fresh intake's
run-cap token after rolling back its discovery transaction, then re-enters with
a request-scoped grant. Conflict retries reuse that grant. Idempotent replays
return before policy resolution and spend no token.

Direct `beginTx` transactions are not retried. Object reads that a transaction
needs run between attempts through `inBlobTx`/`withBlobIO`, which repeats the
transaction with the stored result. Each publication pass batches every manifest
in its snapshot. Fallback readers also batch pending manifests across their
authorized candidates. They wait for earlier candidates before selecting a hit.
At most four transaction passes run. A stable fallback graph needs one fetch
round and one result-consuming pass, regardless of candidate count. Missing or
corrupt memo manifests return a miss after those results are consumed. The GitHub check
reporter holds a session advisory with no transaction open in a separate pool
limited to two connections. Its metadata and callbacks use the operational pool,
including when that pool permits only one connection.

Credential rotation returns counts and skipped secret identities as one
`CredentialRotation` result from the committed attempt. Its secret transform
returns an explicit skip flag. Skips leave the stored envelope unchanged. Each
retry resets all response metadata, and a failed transaction returns none.

Team deletion stores and reads request, completion, recheck and lease times in
Unix nanoseconds. Lease expiry and recheck predicates preserve subsecond
boundaries. Purge's account timestamp uses the same unit.

## Windowed limits

`window_limit.go` owns the durable caps that count events in a log of their
own: the daily invitation cap per team, and the invitation email caps per
inviting account and per recipient address. `claimWindowLimitsTx` runs in the
caller's transaction: it takes an advisory lock on each limit's kind and key
digest on PostgreSQL, sorted by lock name so concurrent requests cannot
deadlock (SQLite already serializes writers), and refuses a request that names
one key twice. It reads the clock once after the locks, counts each key's
`limit_events` rows newer than its window in the order the caller gave,
refuses at the first full limit without writing, and otherwise inserts one row
per key at that time. Rolling the transaction back releases the slot, so a request
refused after the claim consumes nothing. A row keeps the limit kind, the
SHA-256 digest of the key and the event time, so the log outlives the teams,
accounts and addresses it counts without keeping their identifiers; callers
normalize a key with several spellings before claiming. Each limit is declared
in `windowLimits`, the claim refuses an undeclared one, and the retention pass
deletes rows older than the longest declared window. An email claim counts the
account before the address, so a refused account learns its retry time. Schema 44 backfills the team invitation events of
the last day from `invitations`, so the upgrade keeps each team's count.

Three windowed caps count their own records instead. Stripe Checkout Sessions
per team per hour (`billing_pages.go`, `Tenant.CreateBillingPage`) count
`billing_pages` rows, which also carry the request's idempotency key and page,
so the row is the event. Runs per principal per hour (`compute_limits.go`,
`runsPerHourRefusal`) count `runs` by admission subject under the compute-guard
lock the other create-side guards share, and the limit is a team setting. The
sign-up gate (`signup_gate.go`, `tripVelocityTx`) counts `signup_admissions`
over an hour and a day whose start is clamped to the operator's last reset,
trips the gate to the waitlist rather than refusing, and locks the gate row
that mode changes share.

## Durable admission

Schema baseline 17 adds `admission_work`, keyed by tenant, run and job. The store
commits complete logical group grants and one durable arrival per level. Plan
admission commits with release permission. Job admission commits an award-bound
permit enforced by starts and process delegation, including groupless jobs.
Reservations retain their identity through owner handoff. Queue precedence,
grant and renewal use claim-or-owner liveness. Expired reservations do not revive.
Job and run terminal transitions release their records. Released work settles
while plan reacquisition withholds only new releases.

PostgreSQL admission locks use the `admission_work` table identity as their hash
seed. Connections to the same store contend; independent schemas in the same
database cannot make each other defer admission.

Approval predicates and generated expansions use store-owned evaluation release
permission. Approval callbacks hold no groups or compute. Controller-owned
approvals use source-fenced evaluation units. Typed outcomes settle the source
and evaluation through the existing state machine and derived verdict owner.

## Warm capacity

`warm_pool_settings` stores one operator policy for each Cloud class. Every row
starts Off, all counts start at zero, and the start-time target is 20 seconds;
the schema 30 upgrade moves a class still at the earlier 10-second default to 20.
`warm_pool_observations` holds the deployment launcher's last ready, never-bound
node count. The `warm_pool_desired` view expires observations after 120 seconds
and computes Off/Manual/Auto for both SQLite and PostgreSQL. Auto takes the higher
of `ceil(cold waits in 30m / 2)` and warm plus one when the hourly median exceeds
the target while a job is still waiting for a fresh node (an unstarted, unsettled
cold wait), then clamps to min/max. Without that live wait, the latency trigger
would feed on its own output: each new warm node raises `warm`, so the pool would
climb to the maximum whenever any start in the last hour was slow.

Job telemetry in `cloud_job_capacity` is scoped to billing reservations and
grouped by `requested_class`. `granted_class` identifies upsizes,
`waited_for_fresh_node` marks a cold wait, and nullable `claim_to_start_ns`
records claim-to-start time. `started_at` dates starts; pending cold waits use
`claimed_at`. Warm demand and job-start metrics join `billing_awards` by team
and reservation and include only `unit_kind='node'`, excluding plan/eval
preparation. Both upsize windows count execution starts, excluding granted awards
that never start. Retries retain separate reservation facts. These fields belong to
schema baseline 28, with no forward migration.

## Latest-run selection

`latestRunQuery` owns selection for pipeline observations, controller reference
lookups, CLI repository status, and dashboard pipeline summaries. Observation
ranking uses start time (creation time if unstarted), run number, then run ID.
The caller supplies the authorized candidate set before ranking. Pipeline
summaries include started runs and merge queued triggers separately.

The same owner advances and reads success pins for declared blob references.
Pins retain the newest non-publish success by finish time, retaining the existing
pin on a tie. Their key remains team and pipeline. Retention protects that pin.
Default reference lookups still require verified default-branch provenance,
and own-pipeline lookups stay within the reader's sealed repository. Proven
lookups still require the reader's sealed commit and trusted execution hosts.
