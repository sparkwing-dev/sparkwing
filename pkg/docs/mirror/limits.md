# Tenant limits

Limits, operator ceilings and setting precedence have shared declarations.
Controller, host, storage and billing integration still need native acceptance
evidence. This page describes the target policy. It does not establish that
every deployed controller enforces it.

<!-- design:begin -->
## Explicit values and ceilings

An absent value uses its declared default. An explicit zero, false or empty
collection retains its documented meaning. Invalid input fails with its source.
An author value above an operator ceiling is refused rather than clamped.

Intake seals request inputs once. Plan acceptance resolves checkout and code
declarations against that request and the operator ceilings in one transaction.
Retry and resume retain the accepted values.

## Team resource limits

Metered teams may store 1,000 secrets. Each sealed secret value may hold at most
128 KiB, including its encryption envelope. The operator's own team and unmetered
self-hosted deployments retain their secret exemptions. Replacing a secret at
the count limit is allowed if its sealed value fits the size limit.

A team may declare 50 schedules across all repositories. Paused declarations
count. Withdrawn declarations do not. Replacing a repository's schedules checks
the resulting team total atomically. Local peer schedules retain their exemption.
The operator's minimum cron interval still applies.

Each claim and run may mint 30 OIDC tokens, refilled over five minutes on the
controller. A refusal includes `Retry-After`. See [OIDC](oidc.md).

An account that already owns 3 teams that are unpaid in the current payment
mode cannot take on another unpaid team, because each team receives its own
free storage, download and request allowances. A team counts as paid while its settled payments, less refunds and
reversals, are above zero. Teams you belong to without owning them do not
count, and deleting a team frees its place.

The limit applies when you create a team, accept an invitation as an owner or
are promoted to owner of an unpaid team. Taking ownership of a team that has
paid is always allowed. Teams you already own keep working and keep their
allowances even if a refund leaves you above the limit. You then cannot create
or take ownership of another unpaid team until the count is below 3.

A refusal is `422 limit_exceeded`, detail `reason: unpaid_team_limit`. To
continue, add funds to one of your unpaid teams, or delete or leave one, until
you own fewer than 3 unpaid teams. When an owner promotes a member who is at
the limit, the refusal says so without showing that member's teams. The limit is the same for every account; contact
support@sparkwing.dev if you need help. Teams the operator creates with
`sparkwing operator teams create` are not checked when created, but once a
customer owns one it counts toward that customer's limit. Slug uniqueness,
reserved names and the signup waitlist still apply.

Quota refusals name the limit, usage and a remedy. Contact
support@sparkwing.dev to request a higher limit.

## Invitation limits

A team may create 100 invitations in any 24 hours and hold 50 open
invitations at once. A refusal names the limit and the team's usage; withdraw
unused invitations or wait for the window to pass.

Sparkwing emails an invitation only within two daily limits, each counted over
the last 24 hours across every team, including teams since deleted or left. An
email counts once Sparkwing starts to send it, even if the mail service then
fails to deliver it.

- One account sends at most 100 invitation emails. Deleting a team, leaving
  it or creating a new one does not reset the count.
- One recipient address receives at most 5 invitation emails, whatever its
  letter case.

Past either limit the invitation is still created, and its link works for the
invited address; only the email is withheld. The response has
`email_sent: false`. When the inviting account reached its own limit, the
response's `email_note` and the console say the account reached its 24-hour
invitation email limit and name the time, in UTC, after which it can send
invitation emails again. Share the invitation link yourself in the meantime.
The recipient limit is not explained, because other teams' invitations fill
it.

## Operational guards

Read deployment guards and request budgets with
`sparkwing operator limits show --profile deployment -o json`. Set a guard with
`sparkwing operator limits set --profile deployment --setting max_jobs_per_run --value 256`.
These commands use `/api/v1/operator/limits`. The controller validates supported
setting names and returns the applied values. An explicit zero retains the
setting's documented meaning. Missing observations stay absent.

Read storage request budgets with
`sparkwing operator object-store status --profile deployment`. The result includes
per-class counters, bucket ceilings and whether the last measurement completed.
An incomplete measurement keeps its error and running totals.
`sparkwing operator object-store reset-breaker --profile deployment` resets the
breaker with one idempotency key, retained across transport retries.

Each command supports `-o pretty|json|plain`. Deployment credentials require
`operator.limits` or `operator.object_store` for the corresponding operation.
These grants do not confer operator-console powers.

## Execution and records

| Concern | Shared policy |
| --- | --- |
| Local execution | No new execution deadline. Queue wait, approval wait, inactivity and execution have separate budgets. |
| Remote run host | Six-hour default execution budget, configurable by the operator. Child budgets fit inside the owner's remaining budget. |
| Queue wait | Twenty-four-hour default, also bounded by a finite owner deadline. |
| Approval wait | Zero is indefinite where the owner can wait. A finite owner deadline bounds it. |
| Application retries | At most ten declared retries under the same claim. The attempt ordinal advances. |
| Started lease lapses | Separate disruption count, capped at three. An unstarted lapse consumes no attempt or disruption. |
| Generated fan-out | At most 256 jobs in an accepted expansion. |
| Typed output | At most 16 MiB. |
| Error display | Masked, then bounded to an 8 KiB head and tail. |
| Annotation or summary | Masked UTF-8, bounded to 128 KiB. Storage also refuses an oversized raw record. |
| Memo lifetime | Seven-day default, at most thirty days. |
| Schedule catch-up | From two minutes to twenty-four hours. An override also takes zero, which turns catch-up off. |
| Child-run depth | At most ten levels, counting the root run. A deeper child is refused with `409`, conflict detail `limit: max_child_depth`. GitHub reusable workflows also nest ten levels. |
| Children per root | The team setting `max_children_per_root` defaults to 50 descendants across every depth; retries do not count. Team admins set a ceiling from 1 to 1,000 in Team settings or with `sparkwing team settings set --profile work --max-children-per-root 200`; changes are audited. Each child is checked when created. When the root has reached its allowance, creation returns `409`, `limit: max_children_per_root`, with the team's setting, the 1,000 maximum, and instructions to raise the setting or split the work into separate runs. GitHub limits 50 unique reusable workflow definitions per run, rather than invocations. |
| Child run budget | A child spends the hourly run (`max_runs_per_hour`), flood and queue-depth budgets of whoever created its root, not the runner holding the parent's claim. |
| Cloud scratch | Fixed aggregate 20 GiB, including Docker-in-Docker. |
| Cloud Docker | `docker build`, `docker run`, Compose and `--memory` work; privileged and host-level features do not. |

Execution and inactivity deadlines remain distinct. Time spent waiting for
customer approval or unstarted capacity is not execution time.

## Docker on Cloud

Cloud Jobs run as root inside their own Kubernetes user namespace, with a
Docker daemon that is root there too, so `apt-get install` and the Docker
socket work while job code never holds root on the node. `docker build`,
`docker run`, `docker compose`, container-to-container networking, published
ports and `docker run --memory` work.

- `docker run --privileged` is refused: the daemon cannot mount sysfs for it.
- `--cap-add` is accepted, but a container never gets more than the daemon
  holds: `SYS_ADMIN`, `NET_ADMIN` and `SYS_PTRACE` plus the default set, all
  confined to the Job's user namespace. Capabilities such as `SYS_MODULE`,
  `SYS_TIME` or `SYS_RAWIO` have no effect on the node.
- `--security-opt seccomp=unconfined` is accepted but cannot lift the Job's
  own filter, which refuses io_uring, keyrings, bpf, perf events,
  userfaultfd, kexec and module loading for every container.
- Host namespaces are unavailable: `--network host`, `--pid host` and
  `--ipc host` give the Docker daemon's namespaces, not the node's.
- `--device` cannot reach node devices, and host paths, node sysctls and
  kernel modules are out of reach.

The Job's own CPU and memory budget bounds everything its containers use, and
all its processes and threads together are limited to 32768 per Job.

GitHub Actions and CircleCI give root only inside a per-job VM. Run work that
needs those features on a self-hosted runner.

## Uploads and storage accounting

Storage usage comes from committed blob rows and tagged log-stream records.
`GET /api/v1/storage` reports retained event, blob and tagged-log bytes plus
live blob-upload holds. Historical usage counters and bucket listings do not
replace those authoritative counts. Exact ticket replay never charges twice.
Deployment reports sum usage by tenant and period.

Expired staging uploads still count until garbage collection removes them. A
log segment or manifest counts at the size its upload was signed for, committed
or not, from signing until Sparkwing deletes the object: maintenance deletes it
once its retention class has passed since signing, or its run is deleted.

The controller's maintenance pass expires records, marks unreachable
blobs and collects tombstones after the 24-hour grace period. New references
preserve their bytes. Physical deletion failures retain the tombstone for retry.
Sparkwing deletes log objects at their retention class age. An S3 lifecycle
rule must expire each class no sooner than that, as a backstop. A filesystem
backend also expires classed objects during maintenance. The former bucket-reconciliation pass, free-log-share pruner
and `storage_pass` health field are removed.

The controller authorizes `/api/v1/data/upload` and reserves quota before signing
a PUT. `/api/v1/data/commit` verifies physical bytes and rechecks authority before
committing existence, receipts and accounting. Aborted or expired reservations
release pending capacity. A raw digest never grants read or attachment rights.

Sparkwing Cloud applies a storage tier to every team without an explicit quota.
A team that has bought credits at least once gets the paid tier; any other team
gets the free tier. The deployment's default tier and a per-team quota set by
the operator take precedence over both. Every write that grows stored data,
whether a run event, a blob or source upload, or a log segment, passes the same
check. A held team cannot grow its storage, and a team with an empty balance
cannot grow past the free storage allowance (1 GiB unless the operator sets
another) while storage is priced. Cloud prices stored bytes beyond that
allowance at the published rate.

| Tier | Per run | Per month | Objects per run |
| --- | --- | --- | --- |
| Free | 100 MiB | 1 GiB | 1,000 |
| Paid | 1 GiB | 100 GiB | 100,000 |

The prepared pipeline that Sparkwing Cloud builds for a run (the checkout and
the compiled pipeline binary, which is often 20 to 40 MB for Go) is stored once
per digest. The first 256 MiB of a run's first prepared pipeline upload, and its
object, count toward none of these limits. Bytes past 256 MiB, and any further
upload from the run's planning credentials, count as usual. Retained-storage
billing still counts every byte.

For comparison, GitHub Actions caches 10 GB per repository by default, and GitLab
gives free namespaces 10 GiB of storage. GitHub's free plan includes 500 MB of
artifact storage and does not count the runner's own tooling against it. A write past a limit is refused with the
limit it hit and "contact support to raise this limit". Self-hosted deployments
apply no tier unless the operator sets a default tier or a team quota.

Quotas count the team's unique stored bytes. Repeated authorized references do
not multiply that byte count. A team's copy has its own accounting. Financial
and historical usage records survive run deletion.

Read the authenticated team's storage projection with `GET /api/v1/storage`.
Deployment operators manage storage policy through
`PUT /api/v1/operator/object-store/settings`,
`PUT /api/v1/operator/object-store/quotas/{team}` and
`PUT /api/v1/operator/object-store/quotas/{team}/allowance`. These require
deployment object-store authority or the operator console. Team-admin authority
alone cannot change a deployment ceiling.

Read-only remote cache access is an explicit profile opt-in. It permits authorized
verified-default-branch memo, artifact and dependency-cache reads. Publication
has its own policy and accounting. Pipeline binaries stay in the local cache.
See [data uploads](data-uploads.md) and [caching](caching.md).

## What prunes automatically

The store's one active controller deletes eligible records in bounded batches. Run retention preserves each pipeline's newest successful run
and output. Metric retention has its own window. Log retention classes expire
independently of run and output pins. Unreachable blobs pass a tombstone grace
before collection.

Run retention defaults to ninety days on a multi-team controller (deployment
kinds `team` and `cloud`) and to disabled on a single-team controller
(deployment kind `local`). The output window is thirty days, with the
newest-success pin. Free and funded log retention classes are thirty and ninety
days respectively. See [self-hosting](self-hosting.md#bound-storage-growth).

## Shared stops the deployment does not ship

A limit shared by every team refuses healthy customers once aggregate demand
grows, so the shipped defaults leave these off and keep each one as explicit
operator configuration.

- Object-store request budget: no per-minute stop by default, and the
  per-day stop is opt-in. Set
  `--object-store-budget` for an emergency brake. GitHub scopes cache request
  limits to a repository, and CircleCI limits concurrency per account and
  resource class; neither stops every customer on aggregate traffic.
- Team request budget: the `cloud` and `cloud-free` limits profiles no longer
  size one request bucket that all of a team's tokens share. Per-runner claim
  and heartbeat budgets and the controller's request-rate alarm stay, and
  `--requests-per-token-minute` remains an operator setting. GitHub publishes
  limits on runner scale rather than a shared request bucket, and CircleCI
  queues work at its concurrency limit instead of refusing it.
- Hourly run cap: the limits profiles no longer cap runs per principal (600 an
  hour, 60 on `cloud-free`). A GitHub App delivery the cap refused became a
  failed delivery an admin had to process again, so ordinary
  push volume turned into manual recovery. The team queue shed depth stays,
  and `--max-runs-per-principal-hour` remains an operator setting. GitHub
  allows 500 workflow runs per ten seconds per repository, and CircleCI queues
  concurrency-limited work instead of refusing it.
- GitHub Actions enrollment: no cap of 20 bound repositories per metered team
  and none of 20 live Actions credentials per team. A credential lives about an
  hour after its job ends, so the credential cap limited workflow throughput,
  not concurrency. Verified OIDC identity, one exchange per workflow run
  attempt, and the one-hour credential lifetime stay. GitHub
  permits far higher workflow concurrency, and CircleCI bounds active
  execution through plan and resource-class limits rather than credentials.

## Billing and overload protection

Each metered award snapshots its payer, rate, executor and start facts. Job
compute and host coordination have separate sixty-second minima. Plan and eval
units bill per second without those minima. Storage charges add no compute
seconds. Reports read persisted awards and billing checkpoints without advancing
them. See [billing](billing.md#metering).

Run-rate and usage quotas use store-wide counters. Request-rate, ring, stream
and download overload guards are per replica. Their scope must remain visible
when sizing a deployment. The supported controller topology is one replica.
<!-- design:end -->
