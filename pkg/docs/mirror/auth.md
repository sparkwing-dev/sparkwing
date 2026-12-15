# Authentication + authorization

A connection chooses the controller. A credential identifies the caller and its
exact authority. A claim confines execution to the work the controller awarded.

The controller enforces the shared capability policy through store-backed
authentication and transactional authorization. The production constructor wires
root provisioning, credential inventory and rotation, and OIDC identity reads
to concrete store implementations. See
[Credential management](credentials.md) for the CLI surface.

## Cloud operations and test environments

An operator can create a team and its first administrator without OAuth:

```bash
sparkwing operator teams create --team support-test --display-name Support --profile deployment -o json
```

The profile must present a deployment credential with `operator.tokens`.
The matching HTTP operation is `POST /api/v1/operator/teams`, with
`{"slug":"support-test","display_name":"Support test"}`. A configured
operator's direct browser session may also call it with its CSRF proof.

One transaction creates the team, a dedicated account without a provider
identity, its owner membership, the first team-admin capability and a
`team.created` audit record naming the operator. The credential has the owner's
team permissions and no deployment permissions. Its membership and revocation
remain live authorization checks. Like every token holding `team.admin`, it
expires after 30 days, and rotation keeps that expiry. Use it to invite a real
owner, who signs in with their own identity, before the 30 days end. Revoke it
through the team token commands.

A team that nobody signs in to, such as a synthetic monitoring team, renews
under the same operator authority instead:

```bash
sparkwing operator teams reissue-admin --team synthetic --profile deployment -o json
```

The matching HTTP operation is `POST /api/v1/operator/teams/{team}/admin-credentials`
with `{}` or `{"revoke_previous":true}`. It issues a new credential for the
account the team was created with, with the same owner grants and 30-day
lifetime, and records `token.minted` and a `ReissueOperatorTeamAdmin` mutation
naming the operator. The operation refuses with `conflict` and changes nothing
when any member has an email or a sign-in identity, when the team has an open
invitation, or when that account no longer owns the team, so operator authority
cannot take over a team people use or are joining. Such a team renews through
its own owners. Eligibility is judged on current members and invitations: a
team whose people have all left becomes eligible again while the
operator-created account still owns it, so owners of a handed-over team should
remove that account. JSON adds `expires_at` and the `revoked` capability
prefixes to the creation fields.

To renew without downtime, reissue without `--revoke-previous`, mint and deploy
the replacement tokens from the new credential, then revoke each old
administrator prefix with
`sparkwing tokens revoke --token PREFIX --profile NEW-PROFILE`. Earlier
credentials keep working until then or until they expire.

`--revoke-previous` is the compromise response. In the same transaction it
revokes every earlier administrator credential of that account, including
credentials from earlier reissues, and every token and session derived from
them, so tokens already deployed from any of them stop at once. It ends
credentials and sessions only. Invitations, runner bindings, triggers and
secrets made with an old credential survive, so review the team's audit
records for them after a compromise.

JSON returns `team`, `account_id`, `capability`, `prefix` and `grants`.
Plain and pretty output print the capability once. Store that credential in
the recipient's private connection profile. The server persists its digest,
not the bearer. The operation refuses an existing or retired team slug with
`conflict` and makes no changes. It never retries automatically because a lost
response cannot recover the one-time credential.


Use `sparkwing operator teams show --team support-test --job-namespace sparkwing-cloud-jobs --profile deployment -o json`
to read the team identity and its protected node label key and value. The value
hashes the launcher's Cloud Job namespace with the team slug. The launcher sets
that exact team value when it reserves a never-used node, together with permanent
used-team and used-run fences. It never moves a used node to another team or run.
Jobs of the same run may share the node.

Cloud capacity uses one shared NodePool per hardware class and deployment. Its
template identifies the class and Cloud Job namespace and carries the generic
`sparkwing.dev/dedicated=true:NoSchedule` taint. The launcher verifies the node,
NodeClaim and shared NodePool provenance before binding the team. It has read-only
NodePool `get` and `list` access and creates no pools. Team creation requires no
infrastructure change. Without a shared pool for the requested class, a held
award ends as `cloud_capacity_unconfigured`, releases its unstarted credit hold,
and gives the customer support@sparkwing.dev and the run ID as a support reference.
A closed Cloud budget breaker ends such an award the same way as
`cloud_capacity_unavailable` (see [deployment](deployment.md)).
Scaling or exhausted shared pools keep the award pending, with “Waiting for
dedicated Cloud capacity” and elapsed time in run status.

The underlying `GET /api/v1/operator/teams/{team}` returns team ID and display
name to deployment credentials. Financial and console details remain restricted
to console sessions.

This is the Cloud operations, support and test-environment path. Local mode
uses its default team and OS-verified socket. Self-hosted controller onboarding
is outside the launch offering.

## Controller authorization

Capability liveness accepts `issued_at` up to 30 seconds ahead of the store's
wall clock. This covers small backward corrections during time sync or VM
resume, including WSL's roughly 3.3-second steps. Local and hosted controllers
share this check for owners, awards, here handoffs and their ancestry. Issuance
farther ahead is refused. Expiry, revocation and binding deadlines stay strict
against the observed wall clock, with no extra grace. A backward step within
the allowance can delay expiry by up to 30 seconds; a forward step can expire
credentials early. Thirty seconds leaves room for corrections while keeping
the window small. For comparison, [Auth0's Java MVC library](https://github.com/auth0/auth0-java-mvc-common/blob/master/EXAMPLES.md#allow-a-clock-skew-for-token-validation)
allows 60 seconds of JWT clock skew by default.

Embedded controllers supply `WithMetricWriter` for job metric and usage writes,
and `WithOperatorSettingsWriter` for deployment setting changes. Each writer
receives the verified authority and resource target and rechecks them in its
committing transaction. Signup mode and limit changes commit together. Missing
writers return `policy_missing`.

Job metrics use `GET` and `POST /api/v1/runs/{run}/jobs/{job}/metrics`. Process
usage uses `POST /api/v1/runs/{run}/jobs/{job}/usage`. The former `/nodes/` paths
are removed. Request budgets run after policy authorization and use the
credential's team and authenticated holder. A successful empty claim response
spends the polling budget. An award does not. Log concurrency refusals use the
canonical error envelope with `rate_limited` and a reason in `error.details`.


The controller's shared policy routes use the store's authentication snapshot
and binding checker by default. Each request reads current capability ancestry
and account membership. Browser writes use the session-bound CSRF verifier by default. The header
and cookie must match the token derived from the persisted encrypted key, and
the request must come from the same origin. A forged or cross-session token
returns `forbidden`. Session key failures return `unavailable`. Configured operator
accounts use the default console-session adapter. Their direct account sessions
receive `operator_console: true` from `/api/v1/me`, which shows the Operator
navigation link even while waitlisted. Operator console routes bypass the
customer waitlist screen. Customer pages still require admission, and console
API requests still check the configured operator account and direct session.
Verified local peers use
`WithPeerIdentity`, whose callback returns only the transport-verified uid or SID
as a local subject. Request headers and loopback addresses supply neither
identity. The local store must implement peer authentication snapshots and
transactional authority checks before those presentations can execute work.

Embedded local controllers use `Server.HTTP()` for the API and dashboard
handlers in `wingd.LocalHTTP`. The API reads the verified socket identity from
Wingd's connection context. Explicit credentials keep precedence. Browser
requests supply their own authentication. These handlers expose the same capability policy routes as the network controller.
The local publication export at `GET /api/v1/runs/{run}/local-host/snapshot`
requires a kernel-verified local API socket when read as a local peer.
Dashboard sessions cannot export it because publication includes private argument
values. Run execution owners retain their run-bound snapshot access.

Schedule, invitation, billing and storage reads use member
capability policy. The same holds for GitHub App installation, repository,
trigger and extra-repository reads. Schedule and review mutations pass the verified
`Authorized` value to tenant transactions through `WithScheduleWriter` and
`WithRunControlWriter`. Each committing transaction rechecks ancestry,
membership and the selected route alternative. Team administration, run deletion and GitHub App configuration writes use the same boundary. Embedded controllers supply `WithTeamWriter`, `WithGitHubAppWriter` and `WithBillingWriter` for committing transactions. The token-table verifier, its caches and its route fences are removed. Missing adapters fail
with `policy_missing`. Metrics on the API listener uses deployment or console
policy.

Embedded store users authenticate through capability snapshots and use the
tenant or operator capability inventory and mutation methods. The unused
token-table authentication, listing, lookup and revocation APIs are removed.
Here runs use sealed admission and capability issuance.

GitHub App connection pages verify their signed browser flow through the shared
policy router. Connecting, listing administered installations, selecting and
completing a connection require a live account session with `team.admin` in its
active team. Form posts require the session's CSRF token. Provider returns
verify signed state and the browser verifier. Embedded controllers supply
`WithGitHubConnectWriter` for the linked-identity read, single-use state
consumption and installation binding. Each write rechecks the session and
current team ownership. The final bind also rechecks the linked GitHub identity.

Console mutations pass their verified authority to `WithConsoleWriter`.
The transaction derives the audit actor and rechecks the direct operator session.
This covers credit grants, billing trust, standing-request declines, holds,
account/team deletion, waitlist approval, credit settings and installation
unbinding. Waitlist approval requires
an `Idempotency-Key` header. A missing transaction adapter returns `policy_missing`.

Reporting reads use the shared capability policy and the authorized resource's team. This includes run lists, receipts, attempts, steps, events, approvals, debug pauses, pipeline lists and latest runs, trends, runner views, sizing and logs. Unbound machine roots and deployment credentials cannot substitute for team membership. Work and trigger claims receive only the read alternatives declared for their bindings.

Job logs use `/api/v1/runs/{run}/jobs/{job}/logs`, with `/stream` and `/completeness` beneath it. The old `/runs/{run}/logs/{job}` paths are removed. Use `/api/v1/runners` instead of `/api/v1/agents`, `/api/v1/approvals` instead of `/api/v1/approvals/pending`, and `/api/v1/sizing` or `/api/v1/sizing/explain` instead of `/api/v1/capacity/profiles`. Read debug pauses at `/runs/{run}/debug-pauses`. The `paused` alias is removed.

The default tenant adapters recheck secret and git-credential writes in their
committing transactions. They use current team-admin membership and the store
clock. Secret reads select the pipeline from the claim's bound run, check its
sealed declarations and reserved pools, and commit a release audit before
returning the stored envelope. Omitting the run selector does not remove the
claim's binding. Members may read only unmasked values in their own team.

`GET /api/v1/queue` uses the shared capability policy. A member or verified
local peer needs `runs.read` for its active team. Queue groups and advertised
runner headroom belong to that team. Machine roots and work claims cannot read
the team queue. The former `/api/v1/queue/state` path is removed. The local
controller behind `sparkwing dashboard open` also reports its machine's
admission daemon: `daemon_version`, `daemon_uptime_ms`, the `cores` and
`memory` rows and the daemon's holders and waiters. Without a running daemon
those fields are absent, and a daemon that does not answer returns
`unavailable`. A team or Cloud controller has no daemon to report.

Run intake, plan acceptance, job status reads, job transitions, finish,
cancellation, retry and run/job renewal use the shared capability policy. The
controller resolves the resource's team before authorization and derives
actors and fences from the credential. Unknown or ended credentials get
`unauthenticated`. Their HTTP error bodies and refusal headers are identical,
with message `credential is unavailable`; they do not distinguish an unknown
credential from expiry, revocation, rotation grace expiry, epoch changes or ended
membership. Private server audit records keep the specific reason. Response timing
is not guaranteed uniform: ended credentials require additional authority lookups.
Authenticated credential inventory and successful
rotation responses provide lifecycle details to authorized callers. The CLI
uses the selected local profile to suggest signing in or saving a replacement;
a 401 alone does not establish that a saved token was revoked. A live credential
without the grant or binding gets `forbidden`.

Create a run with `POST /api/v1/runs`, submit its plan to
`POST /api/v1/runs/{run}/plan`, and report job state through
`POST /api/v1/runs/{run}/jobs/{job}/transition`. Renew the awarded claim through
`POST /api/v1/claims/{claim}/heartbeat`. Outputs use the authorized
`/api/v1/data` upload, commit and record operations. The controller derives
execution fences from the authenticated claim.

Job-output reads authenticate the consuming job's live award, then authorize
the producer against the consumer's declared dependencies in the same run and
team. An in-run output read cannot select an unrelated job or another run.

An absent route returns the shared `not_found` error before credential
lookup. A method with no handler on a registered path returns
`method_not_allowed` and `Allow`, also before credential lookup. Neither
response renews browser sessions.

`GET /api/v1/runs/{run}/jobs` returns a status array from one committed
snapshot. It accepts member `runs.read` or the live run owner's `trigger.host`.
`GET /api/v1/runs/{run}/jobs/{job}` also accepts that job's live `data.read`
authority. An executor cannot list siblings or read another job through this
route. Both responses use the shared safe job status fields. They omit job
declarations, environment, claim identities and execution settings. The old
`GET /nodes` and `GET /nodes/{nodeID}` paths are removed.

`POST /api/v1/runs/{run}/jobs/{job}/cancel` accepts `runs.control` from a
member or `trigger.host` from the live owner of that run. The state transaction
requests cancellation of held jobs and preserves the holder's result rights.
The first cancellation reason is recorded separately from the holder's
terminal result and reaches the holder on renewal.

`GET /api/v1/runs/{run}/jobs/{job}/failure?generation=N` requires `data.read`
and a declared recovery read edge to that source generation. It returns the
persisted masked job failure, including its stage, or `null` when none was
recorded. Status text is never converted into a synthetic failure. Missing,
duplicate or nonpositive generation selectors return `bad_request` after
credential authentication.

`GET /api/v1/runs/{run}/snapshot` requires a live trigger owner with
`trigger.host` bound to that run. It returns one committed scheduling view,
including generated jobs and empty generator groups. Ordinary members and
work or plan claims cannot read this private owner view. Cancellation and
owner lease loss refuse new reads. A cancellation committed after
authentication appears in the returned snapshot. Accepted expansion bodies,
hashes and source generations travel in the same committed read. Replayed
expansion responses retain each generated job's current state and attempt.

Pipeline sizing uses `/api/v1/pipelines/{name}/sizing`. Members need
`runs.read`. Executable claims need `source.read` and the bound run's exact
sealed repository and pipeline. Bare runner and Actions roots cannot read
sizing. Bootstrap credentials can acquire source but cannot read sizing.
The `job` query selects one job. Omitting it selects the pipeline rollup.
An authorized missing measurement returns `not_found`.

Pins, observations, contention and waits use the `pin`, `observations`,
`contention` and `waits` suffixes on that path. They require `node.report`
and the same pipeline binding. Cancellation permits reporting while the
claim remains live. Member and admin grants cannot bypass this binding.
Writes require an authority-bearing sizing transaction adapter. Without one,
the controller returns `policy_missing` before storing a measurement.
The old `/profile` paths are removed.

Token revocation and member updates use the same policy router. A team token is
revoked at `DELETE /api/v1/tokens/{token}`. Deployment service/operator roots use
`DELETE /api/v1/operator/tokens/{token}` with `operator.tokens` or an operator
console session. Readers and editors may revoke tokens they own or created.
Console credential operations recheck the direct session, lifetime and current
operator configuration in their committing transaction. Team routes derive their active team from the committed
credential. Header and query hints cannot select another team.

`GET /api/v1/team/members` returns the active team's member directory and
requires `runs.read`. An empty team returns `[]`.

`GET /api/v1/credits` and `GET /api/v1/credits/history` require a live member
or verified local peer with `runs.read`. The committed credential selects the
team. Machine roots, executable claims and bootstrap credentials cannot read
the team ledger. Both routes use the common error envelope and authenticate
before checking whether credit billing is enabled. An authorized caller gets
`not_found` when billing is unavailable. History retains the `limit` query
and returns empty grants and charges as arrays.

`PATCH /api/v1/team/members/{account}` accepts a role of `owner`, `editor` or
`reader`. `DELETE` on that path removes the membership; it needs `team.admin`,
except that a member may remove themselves from a signed-in session (not with a
token). The store rechecks the
authenticated authority and commits the role change or removal in the same
transaction. Removal ends the member's existing authority for that team,
including delegated data credentials. Rejoining does not reactivate it; sign in
again to use the new membership. A missing member returns `not_found`. A last-owner change returns
`conflict`. Browser mutations require CSRF proof. Revocation stops descendants'
new controller operations, including those parented to a session. Previously
issued external credentials and signed URLs keep their documented lifetimes.

`POST /api/v1/runs` accepts a `request` and `idempotency_key`. The request names
its team. A bound job creating a child must name its own run and job as the
parent. Intake returns the committed run number and first seal. A here bearer
is returned once. Replaying intake returns the committed response without
another bearer.

`POST /api/v1/runs/{run}/plan` accepts `declarations`, `resolved` and `plan`.
The store validates the second seal against the persisted first seal, including
a retry's preserved source seal. Raw plan snapshots are no longer accepted.
Plan, job-transition and finish requests from ended claims require the exact
recorded body, actor and fence to replay. Mutations recheck authority inside
the store transaction. A lost fence gets `lock_held`.

Job transitions use `/api/v1/runs/{run}/jobs/{job}/transition`. Finish ends the
run and its owner unit together. Published local runs use a separate transition
edge and receive no executable owner. Cancellation carries a reason. Retry
carries an idempotency key and leaves source seals unchanged. Run/job heartbeat
responses carry the committed lease expiry, cancellation and watched jobs.
Every request uses JSON. Bodies cannot replace authority, holders or fences.

Job and step annotations, summaries and step transitions use the same policy
under `/api/v1/runs/{run}/jobs/{job}`. A job claim reports only its own job.
A trigger owner may report its run's jobs, subject to the transaction's holder
check. A local publisher uses its separate run-bound publication authority.
Cancellation permits reporting while the claim remains live. An ended claim
cannot write these reports.

Step reports carry a positive `source_attempt`, `step_id`, state and an
optional masked inner error. The controller derives the actor and claim fence
from authorization. The store owns stale-attempt refusal and committed timestamps. Annotations and summaries accept at most
128 KiB of masked text. The old `/nodes/` reporting paths are removed.

## Data read authority

Download signing and batched presence use the shared capability policy.
A live claim needs its data grant and sealed run/repository/ref binding.
A repository reader needs existing repository authority. Cache grants,
ordinary member tokens and machine roots cannot substitute for either.
Dependency-cache lookup requires `data.read` on a job credential or a
repository cache reader. An editor or owner with repository authority can
mint the repository reader through `POST /api/v1/tokens` with a
`remote_cache` data scope. Refusals name this requirement without reporting
whether the requested cache exists.
Each operation resolves current authority again and checks the read set
before reading metadata. Presence queries omit unreadable digests. Download
signing applies the team's daily byte cap and returns a 60-second URL for
one immutable object. The returned storage headers contain no controller bearer.

## Credential discovery

`GET /api/v1/auth/whoami` uses the shared policy verifier. It returns the
committed subject ID as `principal`, the subject kind as `kind`, and grants
as `scopes`. `team` is present when the credential has an active team.
`token_prefix` names a capability. Sessions and verified local peers omit it.
The response excludes session IDs, ancestry, claim fences and billing facts.
An empty grant set returns `"scopes":[]`.

`GET /api/v1/services` and `GET /api/v1/data/capabilities` use the same verifier
and require an active team. They announce configured services and data transfer
support. Availability is checked after authorization. An authorized caller gets
`not_found` when nothing is configured. Missing or dead credentials receive
`unauthenticated` regardless of service configuration. Bootstrap and eval
credentials cannot use these discovery routes or `whoami`.

All three routes return `Cache-Control: no-store`. Unsupported methods return
`method_not_allowed` with `Allow: GET`. Identity lookup requires an explicit
credential or a verified local peer. An address, query parameter or identity
header cannot supply authority.

The OIDC discovery document at `/.well-known/openid-configuration` and public
key set at `/.well-known/jwks.json` also use the policy router. Providers can
read them without a Sparkwing credential. Both retain their one-hour public
cache header. A controller without an issuer returns `not_found`, and
unsupported methods return `method_not_allowed` with `Allow: GET`.

## Generator expansion authority

`POST /api/v1/runs/{run}/jobs/{job}/expansion` uses the shared capability
policy. It requires `expansion.submit`, the bound source job and generation,
and a live owner or eval lease. Eval of a controller-dispatched run also
requires that the controller still owns the run. The ended source claim cannot submit an expansion.
A generator source reused from a previous run or a memoized result can
finish without a claim. In that case the owner must explicitly send
`"source_generation": 0`. Omitting the field or sending `null` is invalid.

The body supplies `source_generation` and exactly one of `body` or `failure`.
A successful empty expansion uses `"body":{"jobs":[]}`. A failure uses the
shared inner error object with `code` and `message`. The controller derives
the actor, holder and lease generation from authorization. Success and failure
reach the same store transaction, which rechecks authority before acceptance
and owns replay. Unsupported methods return a JSON `method_not_allowed` error
with `Allow: POST`.

## Capability inventory and rotation

All runner enrollment requires an independent account session. Shared runners
require current team administration for enrollment, token
rotation and revocation. Members enroll their own personal machines through
`sparkwing runners add --personal --session-stdin` with an independent account
session. After fetching the session CSRF proof, the CLI attempts logout on
enrollment success or failure. Use a dedicated session because logout ends it
for every client. A token minted by `sparkwing login` ends when its approving
browser session signs out. Supplying that same session to `--session-stdin`
therefore invalidates the CLI token when logout succeeds. Copy the enrollment
cookie from a separate private browser window instead.

The team setting `members_can_add_machines` defaults to true. When it is false,
personal enrollment requires administration too. A personal runner
records the membership epoch, grant and setting that authorized enrollment.
Every use checks them again, and turning the setting off ends members' personal
runners for good: turning it back on does not revive them. Removing and re-adding the member cannot revive
an old credential. Shared runners belong to the team and survive the
registrar's demotion or removal. Revoke a departing registrar's shared runners if they still control the machines or bearer credentials.

Member tokens default to and expire within 90 days. They retain their reported
expiry when the minting session reaches its idle or absolute timeout. Logout,
admin revocation, membership removal or demotion ends them immediately.
Rejoining or promotion cannot revive them. `team.admin` requires
`--allow-team-admin` (`allow_team_admin` in the API) and expires within 30 days.
Omitted expiry uses the applicable ceiling. A requested expiry beyond that
ceiling is refused, including during rotation. The refusal names the applicable
90-day or 30-day maximum and asks for a future expiry within it.
Invitation acceptance checks that the inviter still holds team administration,
and that the account owns the invited address: the last sign-in to verify an
address, through any account, makes that account its one owner. Unlinking the
account's last sign-in that verifies an address, or that sign-in's provider
reporting another address, stops the account seeing or accepting invitations
to it.

Teams can have any number of members, regardless of their funding or payment
holds. Invitation creation and acceptance do not depend on member count.

An invitation takes a plain email address such as `name@example.com`. The
controller refuses a display name or angle brackets around the address with
`400`. The invitation email's subject is always "You're invited to a team on
Sparkwing"; the inviter's name and the team name appear only in the body, in
quotation marks, as names Sparkwing users chose.

Each account sends at most 100 invitation emails in any 24 hours, counted
across every team it has invited from, and each address receives at most 5.
Past either limit the invitation is created without an email. Deleting, leaving
or creating teams does not reset the account's count. See
[invitation limits](limits.md#invitation-limits).

`GET /api/v1/team/settings` returns `members_can_add_machines`,
`claim_ranking`, `max_children_per_root` and `high_trust` under `runs.read`. `PUT /api/v1/team/settings` requires
`team.admin` and names at least one of them. `claim_ranking` takes distinct
tiers from `here`, `personal`, `github-actions`, `self-hosted` and `cloud`, and
an empty list means first come. A self-hosted controller has no Cloud launcher
and refuses `cloud` with 400. `["default"]` restores the default ranking. Changes and their actor, store time and old/new
values commit with an audit event.

Administrators can use
the console's team settings or `sparkwing team settings set --profile work
--members-can-add-machines false`. Members can read it with `team settings show`.

`GET /api/v1/tokens` lists credentials within the authenticated team. Members
need `runs.read` and see their own credentials. A team admin can see the team's
credentials. `GET /api/v1/tokens/{token}` checks ownership of that prefix.
Deployment service and operator credentials use the corresponding collection
and detail routes under `/api/v1/operator/tokens`, requiring `operator.tokens`
or an operator console session.

The collection returns `{tokens:[...]}`. Each row carries `prefix`, `team`,
`subject`, `audience`, `grants`, `created_by`, `issued_at`,
`metered`, and optional `expires_at`, `last_used_at` and `revoked_at`. Times are RFC3339
timestamps. The response omits bearer secrets, digests, bindings and ancestry.
`kind` filters by `account`, `machine`, `service` or `operator`.
`include_revoked=1` includes revoked rows. Duplicate or invalid filters fail.

`POST /api/v1/tokens/{token}/rotate` replaces an owned credential. Only the
owner rotates an account token or a personal machine: a team admin who rotates
another member's token gets 403 and the token keeps working, and revokes it
instead. A team admin rotates shared runners. Deployment
credentials use `/api/v1/operator/tokens/{token}/rotate`. The body accepts
`grace_secs` and optional `expires_at`. Grace defaults to 24 hours and accepts
zero through seven days. An omitted expiry keeps the original expiry. An
explicit expiry must pass the original parent's ceilings or the current root
origin policy. The transaction preserves the original
authority and ends the old credential after the grace window. Explicit
revocation ends that window at once.

The rotation response returns `capability` once, `new` public metadata,
`old_prefix` and the RFC3339 `old_revoked_at`. Do not replay a rotation after
losing its response. Browser mutations require session-bound CSRF proof.

A replacement retains the credential's owner, registration, scope and original
parent. A predecessor can be rotated once. Failed rotation leaves the
credential unchanged.

All inventory and rotation responses use `Cache-Control: no-store` and the
common error envelope. The controller uses its store manager by default. Embedded
controllers can supply `WithCapabilityManager` for their own persistence.

## Browser session lifecycle

`GET /api/v1/auth/session` accepts a live account session from one session
cookie or one `Authorization: Session <id>` header. An Authorization header
takes precedence over cookies. Duplicate headers, duplicate session cookies,
unknown or ended sessions and HEAD are refused. The response includes the
current role, narrowed scopes, session-bound CSRF token and renewed expiry.
Renewal cannot extend the absolute session lifetime. A disabled account-session
license or failed proof cannot renew the session.

`POST /api/v1/auth/logout` takes no body. It ends only the presented session,
requires the session's CSRF header and cookie plus same-origin proof, and
clears the browser cookies on success. A body or query parameter cannot select
another session. Both endpoints return `Cache-Control: no-store` and the
canonical error envelope. Session-key and deletion failures return `unavailable`.

Other policy routes accept the same Session header or one session cookie and
check the configured absolute lifetime without renewing. A malformed header
cannot fall back to a cookie. Dashboard requests reach that proof boundary
before session renewal, so a failed CSRF check cannot extend a live session.

The browser form posts to `POST /logout`. It requires a live session and a
`csrf_token` field matching both the CSRF cookie and the stored session, plus
same-origin proof. It deletes only that session, clears its browser cookies and
redirects to `/login`. It never renews before checking proof. Refusals use the
canonical error envelope. An unavailable session returns `401`; a key or
deletion failure returns `503` and leaves the cookies in place.

A session renewal extends expiry by seven days, but never past 30 days from
creation. Ordinary policy reads and writes check that lifetime without
renewing. The renewal endpoint refuses an over-age session and retains its row
while member tokens depend on its revocation state.
Future-created sessions are refused before renewal and remain unchanged.
An embedder changes the cap with
`controller.Server.WithSessionMaxLifetime`.

Token sign-in ends the browser's prior session unless that session is an ancestor
of the submitted token. The minting session is retained because revoking it would
also end the token and the new session. Explicit logout of the minting session
ends its tokens and descendant sessions. Logging out a descendant ends only
that descendant's authority.

<!-- design:begin -->

## Token format

Controller capabilities start with `swk_`. Node-host capabilities start with
`swn_`. Each contains 256 random bits. The prefix selects the audience. It does
not identify a human, runner or administrator. The issuer records the subject,
team, exact grants, binding and lifetime.

The lookup key is SHA-256 of the complete reference token. Metadata carries a
16-character public `prefix` for selection and audit. Creation and rotation return the raw
bearer once. Metadata lists contain no bearer.

Credentials travel in memory, a private file read by the process, or the private
protocol pipe. Runner and controller processes take a credentials directory.
A job receives a single-use bootstrap file. Credentials never travel in
process environment variables. The node-host hello sends its process-lifetime
credential over the protocol pipe.

A connection profile belongs in the user's private machine file. A project file
cannot choose a controller connection or capture its credential.

## Scopes

Grants are exact names. There is no wildcard grant and no `admin` implication.
Each route declares its accepted credential classes, grants, binding and
liveness checks. A deployment credential cannot stand in for a team member or
an operator-console session.

The shared credential contract defines these recognized grant names:

<!-- credential-grants:begin -->
| Grant |
| --- |
| `runs.read` |
| `runs.write` |
| `runs.control` |
| `runs.state` |
| `nodes.claim` |
| `triggers.claim` |
| `claims.launch` |
| `logs.read` |
| `secrets.read` |
| `approvals.write` |
| `team.admin` |
| `secrets.release` |
| `source.read` |
| `data.read` |
| `data.write` |
| `oidc.mint` |
| `node.report` |
| `node.result` |
| `log.tail` |
| `refs.read` |
| `children.start` |
| `trigger.host` |
| `claim.exchange` |
| `expansion.submit` |
| `operator.limits` |
| `operator.object_store` |
| `operator.tokens` |
| `operator.console` |
| `operator.metrics` |
<!-- credential-grants:end -->

A runner enrollment requests `nodes.claim`, `triggers.claim` and `runs.state`.
The issuer validates provisioning authority. Granted repository access, reserved
pools and metering are server facts. A runner's free labels and a proposed
repository name grant no authority. `triggers.claim` remains a permission name.
Its public work queue is `/api/v1/runners/claim`.

Operational deployment credentials carry `operator.limits`,
`operator.object_store` or `operator.tokens` for their selected operations.
`operator.metrics` reads only `/metrics`, so a Prometheus scraper can hold it
without the power to change limits, signups, storage or credentials.
Trust changes, grants, freezes and operator account deletion require an
operator-console session. Those powers do not follow from a deployment token.
Use the dashboard's `/operator` page for trust, free-credit grants, holds and
the signup waitlist. The retired `sparkwing-ops teams trust`, `credits grant`,
`credits freeze`, `signups waitlist` and `signups approve` commands have no
compatibility aliases. Refunds use the Stripe dashboard.

## Claim ownership

The controller derives the run, job, team, holder, generation, attempt,
repository, ref, reserved pools and billing facts from the awarded row. Caller
headers, labels and request fields cannot replace those facts. A mutation
rechecks the fence in the same transaction as its write. The store clock judges
whether the lease is live.

A live credential with insufficient authority receives `403`. A dead credential
receives `401`. Clients branch on `error.code` and use `details.reason` for the
specific refusal. Every boundary uses the same envelope:

```json
{"error":{"code":"forbidden","message":"operation requires team.admin; owners run sparkwing login --admin for an hour of administration, and other members ask a team owner","details":{"reason":"missing_grant"}}}
```

Grant refusals name the required grants. Secret writes require `team.admin`,
which the owner role holds; an owner gets it from the CLI for an hour with
`sparkwing login --admin`. OIDC minting requires `oidc.mint` on an awarded
or delegated job credential. A team token cannot substitute for that job
credential. These messages describe the operation's policy and include no
resource identifiers. Foreign-team resources retain the same response as
absent resources.

A root that can claim work does not gain arbitrary execution writes. Awarded
credentials carry the operation grants and exact binding needed by their unit.
Run-host ownership and job ownership remain separate. A member's management
rights do not bypass a competing execution holder.

### Repository authority

A missing repository scope (`null`) is unrestricted. An explicit empty scope
(`[]`) grants no repository access. Delegation cannot widen that distinction.
Claim admission checks every ancestor against the same repository evaluator.
Canonical repository keys and enrollment path patterns remain separate types.
Patterns are checked against the work's persisted repository location.

### Claim tokens

The issuer has three operations:

- **Delegate** narrows its parent's grants, binding, repositories, data scope and
  lifetime. It cannot widen authority.
- **Award** creates the fixed credential for work selected under the claim
  transaction. Only launcher authority may select work across teams.
- **Exchange** consumes a bootstrap once and recovers its original unit's
  credential. A concurrent or repeated exchange cannot issue a second one.

Operational units are trigger, plan, eval and job. A here award retains trigger
ownership and follows the requesting capability or session. An ordinary claim
follows its claimant root. A delegated job-process credential follows its
parent and dies when its process exits. Revocation checks capability and session
ancestry, including the nearest here award.

Same-uid pipeline code may still reach a runner's credential. A private pipe or
filtered environment does not isolate hostile processes sharing an OS account.
Cloud jobs run rootful Docker inside a user-namespaced pod on nodes bound to one team and run, never privileged. Those are
accepted deployment boundaries, separate from the claim's API authority.

A pod bootstrap has only source-read and exchange authority. A bootstrap-specific
policy class admits it only to source acquisition and exchange. It cannot read
run metadata, events or approvals. Source initialization can use it before exchange. Exchange revokes it and retains its unit, binding and
billing provenance. The job receives no runner root credential.

Sensitive reads require a live claim. A terminal job has only its bounded window
to finish its own already-started log upload. Expansion submission uses its
live expansion authority. Neither exception reopens general source, secret or
data access.

## Secret ownership

Management access and execution release are separate decisions. An authorized
management read can return a value. Lists contain metadata only. Execution
release requires the bound claim and the accepted plan's secret declarations.
Secret values are encrypted in persistence and masked before rendering.

A secret restricted with `--only-on` names a granted reserved pool. The
controller checks that restriction at plan acceptance and again at release.
Here execution cannot use a pool-restricted secret. A self-asserted label that
spells the pool name grants nothing.

Anyone who can change and run a pipeline can make that pipeline use the secrets
it is authorized to read. Assign that access as carefully as access to the
secrets themselves. Registered secret values are refused in job, step, group
and approval IDs because those identifiers cannot be masked after storage.

## Metered runners

Metering follows server-recorded provenance. Runner labels, request fields and
audience prefixes cannot select billing. Here work inherits the requester and
keeps trigger-to-host billing. A normal award copies the registered claimant's
billing facts. Operational trigger work maps to host billing. Job work maps to
job billing. Plan and eval are separate billable units.

Reservation, charging, claim renewal and settlement happen in store transactions.
An unstarted claim refunds its reservation. A job that starts consumes the
minimum. A host has a separate minimum. Plan and eval have zero minimum and
charge their actual compute. Customer-owned runner wait intervals are excluded.

Billing reconciliation must distinguish cancellation, lease loss and execution
start. Repeating a finish or payment event cannot create another charge.
The CLI's transport tests do not establish these ledger properties.

## Credits

Credit availability and billing policy are team-scoped server facts. Claiming
work cannot bypass an exhausted balance by changing labels or supplying a
billing flag. An insufficient-credit refusal keeps its canonical structured
error. Pricing and compute measurements come from the controller's observations.

## Buying credits

`POST /api/v1/team/billing/checkout` and `POST /api/v1/team/billing/card`
require one nonempty
`Idempotency-Key` header. A committing transaction derives the team, account,
reservation and current billing limits. The checkout service receives that
reservation as its request key. A completed replay returns the recorded URL
without opening another page. Provider failure leaves the reservation available
for reconciliation. API failures use the canonical error envelope. Billing
refusal details include a `reason`. Cloud admissions follow [billing standing](billing.md).


The controller verifies Stripe signatures at `POST /webhooks/stripe`. Checkout
payments, failures and expiry carry the committed provider session identity.
Card setup and card payment outcomes, individual refund updates, early fraud
warnings and opened or closed disputes carry their provider identities and
verified status. The verifier reads a paid charge's 3-D Secure result from Stripe
and checks its identity, payment and test/live mode. It keeps no card details. Metadata grants no team,
credit, attempt or billing authority.

Settlement derives the team and ledger effect from committed billing records
and deduplicates provider events in its transaction. Checkout, card, refund,
early fraud warning and dispute events all settle there, so a provider retry is
never treated as a new credit grant.

Test and live Stripe keys select configuration for the same implementation.
Checkout, payment history, card operations, payment holds and reversals retain
their account authorization. A signed payment event authorizes only its declared
payment operation. It grants no general team or operator power.

## GitHub Actions enrollment and runner metering

GitHub Actions enrollment uses `GET` and `POST /api/v1/runners/github` and
`DELETE /api/v1/runners/github/{repository}`. The dashboard uses these paths.
Each repository, workflow run and run attempt can exchange its GitHub identity
once. Run the Sparkwing runner in one job per attempt. Actions credentials cannot
be rotated. A new workflow attempt receives its own credential. The issuer
bounds its expiry to one hour from the store transaction clock and at most
one hour after the verified GitHub token expires.
Runner metering uses the console-only
`POST /api/v1/operator/runners/{runner}/metered`, selecting an enrolled root's
capability prefix.

Automated payment outcomes enter through the signed provider callback.
Service credentials cannot submit provider outcomes or grant team credit.

## Deployment bootstrap

Mount `bootstrap-admin-token` in the controller's `--credentials-dir`. Its value
is `swk_` followed by the unpadded base64url encoding of 32 cryptographically
random bytes. Constant-byte placeholders, including an all-zero payload, are
refused at startup, even on an initialized store or after revocation. This
refusal does not revoke an already-issued weak credential. The generator only
repairs fresh stores; an initialized store will reject a replacement seed.
[Rotate or revoke the weak credential and remove its mounted file before
upgrading](#weak-bootstrap-credential-recovery).
For a fresh store, generate the file in a private directory:

```sh
(umask 077 && printf 'swk_%s' "$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')" > bootstrap-admin-token)
```

Startup passes a valid seed to the once-only bootstrap
transaction before serving requests.
The store keeps its digest and grants `operator.limits`, `operator.object_store`
and `operator.tokens`. It grants no team membership, `runs.read`, `runs.write`,
runner enrollment or operator-console authority.

A live seed can be reused while setup is unfinished. Issuing the first real
deployment administrator closes the gate, revokes the seed and its descendants,
in one transaction. Remove the mounted seed
after that handoff. A valid seed left mounted after its handoff only logs a warning
at startup, because its digest matches the one that bootstrapped the store; a
different seed still stops startup. An empty input provisions nothing. Private
routes require live credentials even on an empty store. `--require-auth`, which
the chart always passes, also refuses startup without a live deployment
administrator capability.

Create a team and its first team-admin credential with
`sparkwing operator teams create --team support-test --display-name Support --profile deployment -o json`.
The route is `POST /api/v1/operator/teams` and requires `operator.tokens`, or an
operator's direct browser session with its CSRF proof. It creates the team,
owner account, membership and first credential in one audited transaction.
The credential is returned once. Members sign the CLI in with `sparkwing login --controller https://HOST`, and
enroll their own workstation with
`sparkwing runners add --profile work --runner my-laptop --personal`;
both are approved in the browser (see [device sign-in](#device-sign-in)).
Shared runners take an existing team administrator's session instead:
`sparkwing runners add --session-stdin --profile work --runner build-box --repos 'github.com/acme/*'`,
fed by the in-pod `sparkwing-controller admin session --output plain` command when headless. See
[workstation capacity](self-hosting.md#add-workstation-capacity) for the full pipe.

`profiles add` probes `/api/v1/health` and authenticates through
`/api/v1/auth/whoami`, which every live credential may call. Passing this probe
does not grant access to team runs. Set `SPARKWING_CONFIG` as well as
`SPARKWING_HOME` when saving profiles in an isolated CLI home. See
[Self-hosting](self-hosting.md#first-shared-deployment) for commands.

Working-tree submission uses `POST /api/v1/data/source` and
`POST /api/v1/data/source/{upload}/commit` under the submitter's `runs.write`
authority. Each step rechecks current team and repository authority. Signed
transfers carry only object-specific headers. Intake consumes one committed
upload matching its submitter, repository, both source revisions and digest.
It creates a source-only read edge for the awarded run; a member credential
does not gain arbitrary data downloads. Uploaded source has local provenance
and cannot assert GitHub App trust.


A `--deployment=team` controller refuses deployment-admin bearers. `local` and
`cloud` controllers accept them. Console sessions retain their separate account
gate.

### Weak bootstrap credential recovery

If a real deployment administrator already exists, verify that credential can
list operator tokens and that the old bootstrap credential is revoked. Remove
the mounted bootstrap file before restarting the upgraded controller.

If the weak bootstrap credential is still live, treat it as guessable. Before
upgrading, isolate the controller from untrusted traffic and rotate it with zero
grace using the existing CLI and a deployment profile authenticated by that seed:

```sh
sparkwing operator tokens list --profile deployment -o json
umask 077
sparkwing operator tokens rotate --profile deployment --token PREFIX --grace 0 -o plain > replacement-token
```

`PREFIX` is the weak bootstrap credential's prefix from the list, not its full
bearer. Rotation returns the replacement once, revokes the weak credential
immediately and ends its descendants' authority. Store the replacement securely,
update the profile to use it, and verify `operator tokens list` succeeds with it
and fails with the old credential. Remove the mounted bootstrap file, then
upgrade and restart. The replacement is an authentication credential, not a new
bootstrap seed; do not mount it as `bootstrap-admin-token`.

If the upgrade already refuses startup, stop public ingress first. Temporarily
remove the weak bootstrap file and start the same controller/store bound to
loopback with `--addr 127.0.0.1:PORT --trusted-proxy-addr= --metrics-addr=`
and `--require-auth` retained. Clear those separate listeners even if they were
configured previously. Point the deployment profile at this temporary endpoint:

```sh
sparkwing profiles set --profile deployment --controller http://127.0.0.1:PORT
```

Its existing weak credential still authenticates, so perform the rotation above
through that private endpoint. Keep the bootstrap file removed. After verifying
the replacement and old-credential refusal, restore the normal controller
listeners and ingress, then restore the profile's original controller URL with
`sparkwing profiles set --profile deployment --controller ORIGINAL_URL`. A loopback bind
is not protection from other users or processes on the host: use a trusted host
and keep the recovery window short.

After rotation, issue a named service administrator with `operator.tokens` and
any other required operator grants to finish setup; that transaction also
revokes remaining bootstrap setup credentials. If no live administrator remains,
use your established credential recovery procedure; generating a replacement
seed does not reopen the bootstrap gate.

## Operator console

Operator-console sessions own trust changes, credit grants, freezes and
account deletion. Refunds are made in the Stripe dashboard. They also read the standing queue, where team owners'
requests for High standing wait. A grant naming the reviewed request approves
it, and a decline names the request and records the reason its owners see. Deployment tokens manage operational limits, object-store
settings, deployment service credentials and new-team onboarding through their separate routes.
They cannot exchange themselves for console powers.

### Break-glass

When console access is unavailable, the deployment operator can use
`sparkwing-controller admin` inside the controller pod. This is an in-pod
administrative path with its own authority and audit. A remote deployment
credential does not open it. It freezes and releases teams and grants credits:

```bash
kubectl exec -n NAMESPACE deploy/RELEASE-sparkwing-full-controller -- \
  sparkwing-controller admin grant --operator ACCOUNT_ID --team qa-team --cents 500 --reason "QA fixture" --key qa-1
```

It acts on the store the serving controller holds. Once startup succeeds, the
controller records its `--deployment`, `--store`, `--credentials-dir`, where its
database connection landed (server, port, database and schema, or the SQLite
file) and when the store was created in
`$SPARKWING_HOME/deployment.json`. `admin` opens the existing store that record
names and checks that its own connection landed on the same target and store
before it acts. It never creates a store, and it refuses when there is no
record or when the store it reaches differs, for example after `pg-url` was
pointed at a restored copy.

Every grant requires `--key`. Reusing it reports the first grant instead of
granting again. To correct a mistaken free grant, use `--reverses` with its full
reference, for example `--key qa-correction --reverses admin:qa-1`. Keep `--cents`
positive. The command records a negative reversal bounded by the grant's remaining
amount. Paid credits use the payment refund path. Every command requires `--operator ACCOUNT_ID` with
your existing account ID and records that identity in the business event and
operator log. Pod access remains the authority for the command. Audit rows
exclude free-form reasons and store grant keys as digests.

## Retained storage

The controller owns `/data` authorization, records and signed transfers. Reads
check the caller's permitted records and digests. An uploaded digest is not a
team-wide permission to attach it to an unrelated manifest. Every reference
checks integrity, existence and authority.

Signed downloads expire after 60 seconds and verify the digest at EOF.
Revocation does not recall a URL already issued. Retention uses record
reachability and the declared collection window. Missing or corrupt bytes fail
as an error or cache miss. A separate cache service or cache credential is not
part of this model.

## Runner classes

Runner identity, reserved pools, metering and capacity remain separate fields.
Runner enrollment records the labels supplied with `runners add --label` as the
complete set the machine may advertise. Claims with extra free labels are refused
with an error naming the label and the admin command. A runner may advertise a
subset. Fixed identity keys still come from the controller.

Enrollment and admin updates accept at most 32 labels. After trimming whitespace,
each label must be 1 to 128 ASCII characters from letters, digits, `-`, `_`, `.`,
`:`, `/` and `=`. Claims enforce the same bounds. Browser approval accepts
personal runners with an empty allowed set. Enroll labels through `--session-stdin` using a team
administrator's session.

To change the allowed set on Sparkwing Cloud, a team administrator revokes the
existing enrollment and re-enrolls the runner with
`sparkwing runners add --label LABEL --force`.
Repeat `--label` for every allowed label and retain the runner's repository,
trust and service settings. Shared runners use `--session-stdin`. Re-enrollment
issues a new credential and writes the machine's config.

Self-hosted operators with controller pod access can instead view and replace
this set using the existing admin surface:

```sh
sparkwing-controller admin runner-labels --operator ACCOUNT_ID --team TEAM --runner NAME --reason "inspect placement"
sparkwing-controller admin runner-labels --operator ACCOUNT_ID --team TEAM --runner NAME --reason "update placement" --label linux --label deploy
```

Repeated `--label` replaces the complete set. `--clear` empties it. Update the
machine's `runner.labels` separately. Existing enrollments acquire their last
stored advertised labels once when the controller starts the new build. This
preserves runner credentials and configuration. A runner with no stored labels
starts with an empty set and needs an admin update before advertising labels.
New claims never enlarge the set, and credential rotation preserves it. Owner
self-execution rechecks the set for each later job, including runs already owned
when an administrator removes a label. Existing and finished runs remain readable,
and waiting jobs show the placement refusal.

The controller returns granted class and location alongside free labels,
repository fences, active jobs and measured headroom. Missing headroom means
there is no observation. It is not a zero-capacity sample.

Runner and queue views read one tenant-scoped store snapshot. Display names and
holder strings grant no identity. Distinct credentials with the same name remain
separate observations. Accepted renewals refresh liveness without offering a free
slot or refreshing headroom. The controller resolves the inventory reader from
the request's tenant handle. A missing adapter returns `policy_missing`.

A here runner is reserved for its run. Pool access comes from granted
reservations and verified repository authority. The first eligible matching
claim wins under the same matcher used for queued and named work.

## Compute guards

Operator values are ceilings. A pipeline value above a ceiling is refused with
both values and the setting's source. It is never silently clamped.
Execution, queue wait and approval wait are separate bounds. Local runs gain
no execution deadline. A queued job with a bounded owner also ends at the
owner's deadline. Approval zero remains indefinite wherever the owner can wait.

Deployment-wide counters live in the store. One controller holds a store at a
time, which still does not justify process-local financial or authorization
state.

## Teams and sign-in

A signed-in account's active team and membership determine its authority.
Requests cannot select another team merely by naming it. A demotion or removal
changes the membership generation checked by subsequent authorization.
Team-admin authority remains confined to that team.

### Team tokens

Member credentials act for an account in its team. Runner credentials act for a
registered machine. Issuance checks the account or registration and cannot
exceed its authority. Principal text is a display label. It cannot establish
membership, machine identity, reserved pools or metering.

A browser session opened with an account capability retains that capability as
its authority parent. Credential issuance through that session delegates from
its existing ancestry and inherits the shortest remaining lifetime. Independent
member roots require a direct account sign-in session.
Changing a token into a browser cookie does not establish one.
Account credentials carrying a data scope cannot sign in because browser
sessions cannot preserve that scope.

Machine roots require a direct account sign-in session or deployment authority.
Their grants are limited to `nodes.claim` and `triggers.claim`. The store checks
these rules in the transaction that issues the root.

### Deleting a team or account

A team owner deletes a team from the dashboard, or with `sparkwing team delete
--profile NAME --confirm SLUG`. `--confirm` must repeat the slug of the team the
profile's credential belongs to. The command needs a profile token holding
`team.admin`; tokens from `sparkwing login` never carry it, while one created
with `sparkwing tokens create --allow-team-admin` from an administrator token
does. Members without the owner role are refused.

The request takes effect at once:

- every team token is revoked, the requester's profile included;
- members lose the team, and their sessions move to another team they belong to;
- open invitations are withdrawn;
- active runs are cancelled, and schedules stop.

Within a few minutes the controller removes the team's runs, logs, artifacts,
cache entries, secrets, subscriptions, runners and every other operational row,
along with every stored object under the team's namespace. It sweeps once more
75 minutes later for anything a finishing upload wrote in between. Credit,
charge, checkout, refund and dispute records stay, linked to the team's slug,
because accounting law requires them. The operator's audit log keeps its
records of the team's events, such as run cancellations and deletions. The
slug stays reserved and cannot be reused. `GET /api/v1/me/team-deletions` shows the requester each deletion's
state.

An owner cannot delete their only team through team deletion. Delete the account
from **Your account > Delete account**, or use `sparkwing account delete
--profile NAME --session-stdin`. The profile selects the controller, and stdin
supplies a direct account session signed in within the last 10 minutes. An old
session can read the preview, but cannot confirm deletion. Sign out and sign in
again when prompted, then supply the new session. A
profile token cannot delete an account. Prefer the dashboard to avoid copying a
session. The preview lists every team where you are the only member. Their runs
and operational data go with them. Type the account ID to confirm in the
dashboard. In the CLI, first read the preview, then repeat the account ID with
`--confirm ACCOUNT_ID` and each listed team with `--confirm-team SLUG`.
Waitlisted accounts and accounts without a team can open **Account** from the
top navigation to reach the same deletion page.

`GET /api/v1/me/deletion` returns `account_id`, `teams`, `blocked_teams`,
`sign_in_required`, the shared-token `credential_notice`, and the documentation-owned
`archive_notice`.
`DELETE /api/v1/me` requires `confirm_account_id` and `confirm_teams`. The
transaction rechecks the exact team list and refuses a stale confirmation.
It removes your identities, sessions and memberships and revokes every token
you hold or created, including descendants. Other browser and CLI sessions
stop working immediately. This includes runner and CI tokens you created in
shared teams, even though those teams remain. Another member should replace
those credentials before deletion to avoid breaking runners or integrations.
Sole-member teams close immediately and enter the same retrying cleanup as team
deletion. If you are the sole owner of a team with other members, deletion is
refused. Transfer ownership or delete that team first. Accounts without a team,
including waitlisted accounts, can delete themselves too.

Shared-team runs, logs, artifacts and other team-owned history remain for the
remaining members. Selected execution actor fields, such as
`runs.created_principal`, are relabeled as "deleted user". Other creator and
financial references retain the opaque account ID. [Account deletion
retention](account-deletion-retention.md) names those columns. User-supplied
content, including logs and artifacts, may still contain personal information.
That content follows the team's retention policy and is excluded from account
identity erasure. Financial records remain for accounting. Sparkwing Cloud keeps
account IDs in audit records for 400 days for security and abuse investigation.
Self-hosted operators configure their own audit horizon. OIDC audit rows retain
keyed audience and subject digests, their key ID, and fixed tracing identifiers.
They contain no raw OIDC audience or subject after the controller completes
schema 40 reconciliation. An operator holding the external key and a candidate
can still confirm a match. This retained evidence is pseudonymous, so deletion
does not promise that it cannot be linked to a known candidate. See [audit
investigation](oidc.md#audit-investigation).

Cloud live account identity and authority disappear in the request transaction.
Team data normally disappears within minutes, with a final sweep 75 minutes
later for finishing uploads. Failed purges retry and are not completed erasure.
RDS automated backups have a seven-day recovery window, but not every copy
expires within seven days. Accounts which existed on or before 2026-10-02 may
remain in encrypted operator archives. The SQLite pre-cutover archive from
2026-09-15 follows a 365-day lifecycle plus 30 days for noncurrent versions,
ending around 2027-10-15 with asynchronous S3 expiry. PostgreSQL controller and
billing archive copies under `postgres/` are removed
within about 70 days of being taken. They expire after 35 days, then S3
permanently deletes the old version up to 35 days later. Dumps taken before the
rule took effect follow it from the date it was applied. Dumps already older
than 35 days become eligible for expiry then, and their stored bytes are removed
up to 35 days later. S3 rounds expiry up to midnight UTC and deletes
asynchronously, so these timings are approximate. Accounts created after
2026-10-02 are not in the 2026-09-15 or 2026-10-02 archives. See [Account
deletion retention](account-deletion-retention.md).
Shared-team history, retained creator IDs, financial records, reserved team
slugs and audit history are the other exceptions above. Self-hosted operators
own their backup and object-version retention and must verify their own policy.
See [deleted data in backups](backup-restore.md#deleted-data-in-backups).

Operators retain `DELETE /api/v1/operator/accounts/{account}` for support
requests. It uses the same account erasure and team cleanup rules.

### Device sign-in

`sparkwing login` and a personal `runners add` without
`--session-stdin` get their credential through a browser approval, so nothing
is copied out of a browser. Both need stdin and stderr on a terminal, so a code
never lands in a script's log:

1. The CLI sends `POST /api/v1/auth/device` with the machine name, the team it
   may join when `--team` is given, and what it asks for: a member token's
   grants, or a personal runner enrollment. The body is capped at 16 KiB. The controller
   returns a device code once, an eight-letter user code, `/device`, a
   10-minute lifetime and a 5-second poll interval.
2. The CLI prints its own controller URL plus `/device` and the user code. The
   page address never comes from the response. When `--dashboard-url` configures a
   separate console origin, the controller redirects `GET /device` there. The
   redirect uses only that configured origin and drops request query parameters.
3. A signed-in member opens `/device`, types the code, and sees the machine or
   runner name, the team, the exact grants, the runner's repositories and the
   time left. A request naming another team is refused. Approve and Deny post the code to
   `/api/v1/auth/device/approve` or `/deny`.
4. The CLI polls `POST /api/v1/auth/device/token`. An approved request is
   redeemed once: the controller issues the credential then, under the approving
   session. The CLI prints the team before it saves the token or writes the
   runner configuration, and refuses a team other than `--team`.

When login replaces a saved token, already ended or unknown tokens need no
cleanup. A failed attempt to revoke a live token still prints a warning.

Lookup, approval and denial need a direct account session with its CSRF proof,
as issuing a member root does; a session opened from a token cannot approve.
They allow 10 code entries per account per minute, and an unknown, expired or
decided code is refused the same way. A member token carries the requested
grants, or the approver's `runs.read`, `logs.read`, `runs.write`, `runs.control`
and `approvals.write` where the role holds them; it never carries `team.admin`
(see [Administration step-up](#administration-step-up)).
It is the same token the console's Create CLI token issues: its parent is the
approving session, it expires after 90 days, and logging that session out ends
it. Browser approval enrolls personal runners only, because a code can be
phished: shared runners, reserved pools, trust classes, platforms and launchers
are refused when the request starts and keep `--session-stdin`. Approval runs
the store's own issuance check for the request, and redemption runs it again
with the session's liveness, membership and grants at that moment, so an
approval never yields more than the approver holds then.

Codes are single use and bound to the store that issued them: another
deployment does not know them. A poll inside the interval returns `slow_down`
and adds five seconds, up to a minute. Refusals carry `details.reason`:
`access_denied` after a denial or cancellation, `expired_token` after 10
minutes, and `invalid_grant` for an unknown or already redeemed code.
`POST /api/v1/auth/device/cancel` lets the device withdraw its own request; the
CLI sends it when interrupted. Starting a request shares the sign-in limit of
30 per client per minute. Each decision writes a `device_login.decided` audit
row with the approver and an opaque request id, and the issued credential
writes `token.minted`.

Only approve a request you started yourself in the last few minutes. A code
someone sends you asks you to sign their machine in as you.

### Administration step-up

A device code can be phished, so `sparkwing login` never carries
`team.admin`. Team owners get administration from the CLI with
`sparkwing login --admin`, which steps up a profile that is already signed in:

1. The CLI sends `POST /api/v1/auth/device/step-up` with `kind` `admin` and the
   machine name, authenticated by the profile's member token. The controller
   records that token's account and team in the request and returns the same
   codes as a device sign-in. The public `POST /api/v1/auth/device` refuses kind
   `admin`, and a direct browser session cannot start a step-up.
2. The approval page shows the request with a red warning that names what
   `team.admin` can do. Lookup and approval refuse a session of another
   account, so a code someone sends you cannot be approved by you or anyone
   else. Lookup and approval also refuse an account whose role lacks
   `team.admin`, which only owners hold. Approval needs a browser sign-in from
   the last 10 minutes and otherwise answers `reauth_required`; lookup reports
   `sign_in_required` so the page offers to sign in again.
3. Redemption issues two credentials under the approving session. One is a
   `team.admin` member token that expires one hour after redemption and also
   holds the grants of the token that started the step-up. The other is a
   fresh member token with exactly those grants, expiring when the starting
   token would have. The second replaces the terminal's member token, because
   a fresh browser sign-in ends the earlier session and the tokens it approved,
   and a step-up never widens the terminal's ordinary access or lifetime.

The CLI saves the administration token as `controller.admin_token` with
`controller.admin_expires_at`, beside the re-issued `controller.token`, and
revokes the profile's previous tokens. The profile uses the administration
token until it expires and then the member token. `sparkwing login`,
`profiles add --force`, `profiles set` with a new token or controller, and
`profiles delete` drop the administration token and revoke it at the
controller that issued it, even when the command points the profile at a
different controller. When one of them cannot confirm that revocation, it
exits with an error that names the token and that controller, and either the
`sparkwing tokens revoke` command that ends it or, when the profile no longer
names that controller, its console's Machines page. `profiles delete` then
keeps the profile; the others have already saved their change. `profiles
delete --keep-token` leaves both tokens live. Demotion, removal,
signing out of the approving browser session and revocation end it at once,
as they do every member token.

### Linked sign-ins

Google and GitHub identities can be linked from an authenticated account.
A matching email address alone must not merge two accounts. Linking and
unlinking identities require the account's authorized session. A provider's
verified identity and the application's team membership remain separate facts.

Linking starts at `POST /auth/{provider}/link` with one `csrf_token` form field,
the matching CSRF and session cookies, and same-origin proof. It requires the
account's direct provider session from the last ten minutes. An account-token
session cannot add sign-in methods. The flow binds its account, session,
provider and PKCE verifier, expires after ten minutes, and can complete once.
The existing limit is ten link attempts per account per minute.

`GET /auth/{provider}/link/complete` uses that same session and flow cookie.
It consumes the flow before provider access and attaches only the verified
provider identity. Neither endpoint renews the session or accepts an
Authorization header. A refused link returns to `/account/sign-ins?refused=<reason>`,
and the page says what happened and what to do.
Controller construction binds the store operator as the identity-link writer
for committing session and nonce checks. A missing writer returns `policy_missing`.

A nonlocal dashboard requires a live session for its private pages. Its login page remains available to
signed-out browsers. `Dashboard.Local` selects local pages without browser login.

### Sign-up gate

The deployment's sign-up settings decide whether a new account proceeds or
waits for admission. The operator controls those settings. A team role or a
supplied email does not grant an exception. Authentication and tenant isolation
still apply after admission.

When an operator admits a waitlisted account, the controller makes one attempt
to email the account's verified address, with a link to sign in to the
console. The email follows the committed admission: a retried approval or an
account that is already admitted sends nothing. A failed send leaves the
account admitted and logs the account ID with a failure class, never the
address. An account without a verified address is admitted without an email.
Admission at sign-in, as a listed operator account, sends no email because the
person is already in the console. Accepting a team invitation joins that team
at once and leaves the account waiting for its own workspace. A waitlisted
account's join counts as an admission toward the hourly and daily sign-up
limits only while the deployment does not force the waitlist, the operator's
sign-up mode is open, fewer than 100 accounts are admitted and the join stays
within those limits. Otherwise the account joins without counting. When the
mode and capacity allow admission but the join would cross a limit, it closes
the gate as a sign-up would. Without
`--email-sender`, the controller logs the email's subject instead of sending
it. `/api/v1/me` returns `admission_email: true` for a waitlisted account when
the deployment has a sender and the account's address is verified, and the
waitlist screen promises the email only then.

## Unauthenticated endpoints

Public discovery, sign-in, device sign-in start, poll and cancellation, provider
callbacks, webhooks and signed data URLs use their declared proof requirements. A route being reachable without a bearer is
not an authorization bypass. A signed URL, verified webhook or provider proof
is valid only for its own operation. Every registered route declares its proof.

## Dashboard authorization

Browser sessions use account and team authority. State-changing browser requests
also require the session's CSRF protection. A session cookie is not a deployment
service credential. Operator-console powers require the console's session
checks. Membership and session ancestry remain live authorization inputs.

All controllers use Secure `__Host-sw_session` and `__Host-sw_csrf` cookies.
Browser login requires HTTPS or a loopback origin (`localhost` or `127.0.0.1`),
including a port-forward or SSH tunnel. Session enrollment clients send
`__Host-sw_csrf` with the proof returned by `/api/v1/auth/session` for enrollment
and logout. The URL scheme does not select the cookie name. The web client
reads only `__Host-sw_csrf`.
See [Serving the dashboard over HTTPS](self-hosting.md#serving-the-dashboard-over-https)
for deployment routes.

Secure prevents a session cookie crossing a remote HTTP connection in clear text.
Cookies have no port scope, including Secure `__Host-` cookies. Another service
on a loopback port can still receive `__Host-sw_session` and read or plant
`__Host-sw_csrf`. The Origin check and the CSRF token tied to the session protect
writes there. Do not run untrusted services on loopback alongside the dashboard.

### Google and GitHub sign-in

Provider sign-in verifies the callback state, proof-key flow and provider token
or identity response. It checks the configured redirect origin and the provider's
identity and verification claims. A refused sign-in returns to
`/login?refused=<reason>` (keeping `next`), and the sign-in page says what
happened and what to do. The reason is one of a fixed set that names no
account or provider detail: `expired`, `cancelled`, `email_unverified`,
`account_exists`, `no_team`, `reauth_required`, `direct_sign_in_required`,
`identity_linked_elsewhere`, `identity_already_linked`,
`provider_already_linked`, `rate_limited`, `unavailable` or `failed`. A refused
invitation acceptance carries `invitation_not_found` or `invitation_closed`
in `error.details.reason`. The store finds an invitation only through
an address the account owns, so a missing invitation and one sent elsewhere get
the same `invitation_not_found` answer; expiry and use are reported only for the
caller's own invitation. The refusal asks the user to sign in with the account
whose verified email matches the invitation, or ask a team owner for a new
invitation. Linking a provider does not grant repository
trust. GitHub App intake separately verifies its webhook and clones its exact
SHA. A subsequent branch-head lookup cannot replace that proof.

## Signing in

Sign in on the controller's configured dashboard origin and select the team you
belong to. Run `sparkwing login` or `sparkwing runners add` and approve its code
on the dashboard's `/device` page, or create a credential in the console.
Controller enrollment checks account and machine authority. Possessing a
repository URL or typing a team name supplies neither.

<!-- design:end -->

## CLI

See [Credential management](credentials.md) for the implemented client surface.

<!-- design:begin -->

## Credential lookup

Capability lookup uses SHA-256 of the complete random token. Password hashing
remains a separate account concern. Every authenticated request reads current
authority, ancestry, membership and expiry in one store snapshot. The controller
has no bearer verification cache.

## How long revocation takes to bite

Revocation advances the affected authority generation in the same transaction.
Every descendant depends on live ancestry. Each request reads those facts again.

Revocation cannot recall a signed URL or an external GitHub or OIDC credential
already issued. Those retain their separate expirations. Stopping a runner is
not proof that an external credential was recalled.

A normal database restore keeps sessions, API tokens, runner and machine
credentials, and API/local schedule consent valid. Recover revocations, member
removals and demotions since the backup from the controller's audit log stream,
kept outside the database. Its revocation lines identify token prefixes,
accounts, machines or GitHub repository IDs and the team. Session logout and
replacement identify the ended session by `session_digest`, `revoked_account_id`
and `revoked_team`, including when the browser signs in as another account.
Controller logs fingerprint credential shapes in messages, attributes and errors.
Public token prefixes remain readable. Follow the operator runbook kept outside this repository.

For a stolen database, leaked keys or another security incident,
`sparkwing-controller restore prepare --sign-out-everyone` rotates the external
credential epoch. All earlier credentials and API/local schedule consent then
need replacement. See [Backup and restore](backup-restore.md#restore).

## When a runner's token dies

A dead root prevents new claims and invalidates descendant authority. Work that
cannot renew its claim stops. Replace the machine's private credential and
restart its supervised runner.

The final machine configuration uses `runner`, `credentials_dir`, `repos` and
labels. Native enrollment and service refresh must use that schema before
they can establish recovery behavior. Client fixtures do not establish config
hot reload, hourly parking or automatic resumption.

<!-- design:end -->

## Sealed execution trust

Intake seals the proven repository and verified default-branch fact in the
request. Claim issuance seals the host kind and cache scope in award authority.
Secret release, OIDC, source credentials, cache writes, latest-output reads and
repository-scoped runners read those facts. A submitted repository name never
establishes proof. Personal machines and here hosts cannot claim proven runs.
Job credentials additionally require the GitHub compare result sealed at intake
for both the source and execution commits when they differ. Pull refs compare
against the same-repository PR head branch. Merged PR runs compare against their
base branch. An asserted run can still have repository proof: a branch-pinned
`source:` selected through the App may receive a repository credential when both
commits pass the intake compare check. The asserted trust class alone does not
refuse that credential. Exact-revision children inherit their parent's seal.
Changed-revision and cross-repository children inherit no repository proof.
A changed-revision child in the same repository may receive a fetch-only GitHub
App token after intake compares both its source and execution commits against
that repository's branch or tag. The compare must return `identical` or `ahead`.
Unreachable commits, unknown compare results and cross-repository children receive
no token. Push the commit to a branch or tag in the parent's repository and start
a new run, or upload the source.

Fetch-only permission is sealed separately from repository proof. The child stays
asserted and receives no stored Git credentials, extra repositories, team or
pipeline secrets, or OIDC tokens. The App token requests only `contents: read`
for that repository's numeric ID. Issuance and its committed audit require the
current source-acquisition attempt's live authority, lease and generation.
Fetch-only tokens keep GitHub's provider lifetime of at most one hour, including
after the attempt ends. Sparkwing does not recall issued tokens. Public
repositories can still be fetched anonymously. Shared-secret eligibility does
not grant source credentials.
Verified cache fallbacks use the sealed repository proof. Unproven
runs read and write their own data scope. Unknown claimant shapes use the
personal host boundary and cannot claim repository-proven work.
GitHub compare responses include file patches even when commit pagination is
limited. Large comparisons retain verification when their status proves
reachability. If the intake compare cannot reach GitHub, times out, receives a
5xx or supplies unreadable JSON or an unknown status, webhook, native trigger
and schedule intake admit the run as asserted without repository proof. It
receives no job credentials, proven-repository secrets or
proven OIDC claims. Run status explains why verification failed. Definite
negative compare answers, including diverged, behind and 404, retain their
existing behavior.

Latest pipeline references select verified default-branch work unless the
pipeline declares `sw.FromAnyRun()`. A reference declared with
`sw.FromProvenRunAtCommit()` reads only a run at the reader's own sealed commit
whose repository was proven (an App delivery, an Actions push, a schedule, or
code the controller fetched from GitHub) as the reader's proven repository, and
that intake sealed as proof eligible: it set no run option outside an
allow-list of options that only place, schedule or present a run, so no
`--only`, `--start-at` or `--stop-at`, no dry run, no debug and no
`--pause-before`, `--pause-after` or `--pause-on-failure` (a paused
job can be attached to and edited), and any option added later also keeps it
from counting (see [security](security.md)). The run must also have
sealed no environment variables, because a submitted `GOFLAGS` or similar can
change what its jobs judged, and every job that did not skip must have run on a
trusted host (see [security](security.md)). The newest such run in which the referenced job
succeeded answers, so a newer run that skipped the job does not hide an older
one that ran it. An asserted run, such as a
plain local run, proves no repository, so it neither reads nor satisfies such
a reference.
