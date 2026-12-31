# Self-hosted runners and Cloud operations

The launch offering is Local and Cloud. Self-hosted runners register to Cloud.
Operating your own shared controller is outside the launch offering. The
controller deployment material below also describes Cloud operator setup.

## Direct local execution

Run a pipeline on the machine where you invoke Sparkwing:

```bash
sparkwing run build
sparkwing dashboard open
```

The local controller starts on demand and owns its home and state store. The
local runner hosts the run. Profiles select controller connections. Publication
and remote-cache reads are separate opt-ins. See [Local execution](local-execution.md)
for the execution and lifecycle integration boundaries.

## Cloud controller and dashboard

Run `sparkwing-controller --help` for the controller startup flags. Use
`--credentials-dir` for mounted credentials and `--credential-epoch-dir` for the
persistent writable epoch directory.

Live log buffers keep up to 512 KiB per node and 64 MiB across at most 1,024
nodes. A node that stops writing without finishing releases its buffer after
10 minutes. These limits are fixed; durable log storage is unaffected.

The [`sparkwing-full` Helm chart](../charts/sparkwing-full/README.md) is the
repository's Kubernetes deployment surface. It requires an explicitly compatible
image set. The final deployment uses one controller, authorized object storage
and runners or a launcher. Cloud Jobs require exclusive team nodes, Docker and
enforced network isolation. Chart rendering alone does not prove those properties.

The opt-in `k8s-e2e` pipeline requires an explicit cluster and image set. It does
not create or delete a cluster. Set `SPARKWING_K8S_E2E_LICENSE_FILE` to a valid
signed multi-team license. The harness first starts `deployment=local` without
the license and creates its team through `POST /api/v1/operator/teams` with the
deployment bootstrap credential. It then mounts the license and upgrades to
`deployment=team` before opening an independent administrator session to enroll
the runner. Team mode refuses deployment bearer authentication. The harness
uploads its committed fixture as a source bundle. It checks execution, logs,
cancellation, retry and retained state.
GitHub webhook intake and remote Git fetching need separate integration evidence.
Native deployment parity remains a launch check.

Retention checks use the PVC mounted as the controller's `data` volume. The
controller component label also matches the separate credential-epoch PVC.
Image tags stay strings in the harness values, including numeric tags.

### Serving the dashboard over HTTPS

Browser login uses Secure `__Host-` cookies. On `http://localhost` or
`http://127.0.0.1`, browsers accept these cookies without certificate setup.
For remote access, use HTTPS or bring the connection to loopback:

- **Port-forward or SSH tunnel.** Keep the chart's ingress disabled and use
  the `kubectl port-forward` command printed in the Helm notes. For a release
  named `sparkwing` in namespace `sparkwing`, run
  `kubectl -n sparkwing port-forward svc/sparkwing-sparkwing-full-controller 8080:80`.
  For a remote controller listening on port 8080, run
  `ssh -L 8080:127.0.0.1:8080 user@controller-host`. Open `http://localhost:8080`.
- **Kubernetes ingress.** Set `ingress.enabled=true` and configure `ingress.tls`.
  For example, with cert-manager installed and a Let's Encrypt ClusterIssuer
  named `letsencrypt-prod`, use the values below. Configure that issuer's ACME
  challenge solver for your ingress controller or DNS provider first.
  See [cert-manager ingress certificates](https://cert-manager.io/docs/usage/ingress/).

```yaml
ingress:
  enabled: true
  annotations:
    cert-manager.io/cluster-issuer: letsencrypt-prod
  hosts:
    - host: sparkwing.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - hosts: [sparkwing.example.com]
      secretName: sparkwing-tls
```

For a native controller, [Caddy](https://caddyserver.com/docs/command-line#caddy-reverse-proxy)
can terminate HTTPS. Run the controller and proxy in separate terminals, adding
your normal controller credential flags to the first command:

```bash
sparkwing-controller --addr=127.0.0.1:8080 --trusted-proxy-addr=127.0.0.1:8081
caddy reverse-proxy --from https://sparkwing.example.com --to 127.0.0.1:8081 --header-up 'X-Real-IP: {http.request.remote.host}'
```

Point the hostname at the proxy and allow Caddy's certificate validation traffic.
The trusted listener serves the same API and trusts `X-Real-IP` for client
addresses. Only a proxy that overwrites that header may reach it. It also accepts
`X-Forwarded-Proto: https` as TLS evidence, which enables HSTS and requires HTTPS
Origins for cookie-authenticated writes. The ordinary `--addr` listener ignores
those forwarded headers. Restrict the trusted listener to the proxy. See
[Client addresses behind proxies](#client-addresses-behind-proxies).

### First shared deployment

This is Cloud operator setup. Controller bootstrap credentials grant deployment
operations. Team membership requires a team credential. Runner enrollment requires
an independent account session with current team administration.
Create a team and its first administrator through the audited operator command:

```bash
sparkwing operator teams create --team support-test --display-name Support --profile deployment -o json
```

The deployment profile needs `operator.tokens`. The command returns the owner
`account_id` and the first team credential once. Keep that account ID for
headless runner enrollment below. See [Deployment bootstrap](auth.md#deployment-bootstrap)
and the [controller chart](../charts/sparkwing-full/README.md) for credential files.

That credential expires after 30 days. A team that keeps no human member, such
as one whose tokens feed monitoring, renews it before then with
`sparkwing operator teams reissue-admin --team support-test --profile deployment`,
then deploys tokens minted from the new credential and revokes the old one with
`sparkwing tokens revoke`. The command refuses a team with any member who signs
in or an open invitation; see
[Cloud operations](auth.md#cloud-operations-and-test-environments).

Team members save their credential with `profiles add --token-stdin`. The command
checks health and authenticates through `/api/v1/auth/whoami`. A deployment
credential can pass the probe while remaining unable to call team routes.

When isolating the CLI with `SPARKWING_HOME`, set `SPARKWING_CONFIG` to a private
config path before saving a profile. The runtime home does not relocate the
machine config.

### Console help contact

`--support-contact` names an email address or an http(s) URL. The dashboard's
Help button, at the top right of every page, its limit messages and its
server-error messages show it. Without it they tell people to contact their
Sparkwing administrator. Startup refuses any other value.

### Node log retention

The log storage contract assigns a retention class before signing segment
uploads. Sparkwing deletes log objects at the class age itself, so an
object-store lifecycle rule per class is a backstop: expire it no sooner than
the class, and set it longer (for example the class plus seven days). An S3
controller with `s3:GetLifecycleConfiguration` reads the rules once at startup
and logs a warning for each class without one; it never refuses an upload for
a missing rule. The shared free and funded classes are thirty and ninety days.
Filesystem storage uses its backend's retention mechanism.

Log reads reauthorize at the controller and cover tagged job-attempt and
trigger, plan or eval subjects. Log expiry is independent of newest-successful
run and output pins. Verify retention through persisted reads after completion.
Native signing, lifecycle verification and final completeness still need
integration evidence. See [log completeness](observability.md#log-completeness).

### One active controller

A store has one active controller. Before migrations, startup writes or serving,
a PostgreSQL controller takes a session advisory lock derived from the database
and Sparkwing schema on a dedicated connection. A second controller blocks as a
standby. It logs the controller advisory lock's database and numeric key once,
with instructions to wait for or stop the active controller, or cancel the standby
startup. The standby does not serve HTTP until it acquires the lock, so health
and readiness remain unavailable while it waits. Promotion bumps the `controller_epoch` row in the same transaction
that takes the lock. Every write transaction holds a shared lock on that row
and checks its promoted epoch. Promotion waits for in-flight writes to finish.
The former controller's later writes abort and trigger fail-stop, even before
its lock watchdog runs. The active controller checks the connection and lock every second,
with a five-second query timeout. Losing either exits the process non-zero
immediately, without draining. Its supervisor restarts it, and a waiting standby
can take over. SQLite controllers hold the home's `wingd/d.lock` OS file lock
before opening the store, through shutdown. Another controller or wingd on the
same home fails fast. Break-glass admin can still use the store.

Webhook ordering, bucket measurement and write guards, request budgets and live
log tails use the active process's state. Cross-controller webhook ordering and
storage-state propagation are therefore outside this topology. Several active
controllers require a separately reviewed design. Standbys using filesystem
data must share the active controller's `SPARKWING_HOME`. S3 data is shared
through the bucket.

`--payment-mode` remains a shared setting written at startup. Every controller
on one store must declare the same value.

### Declared deployment

The controller is told what it is; it never infers it from which files happen
to exist, and it settles the answer once at startup.

| Flag | Values | Meaning |
|---|---|---|
| `--deployment` | `local` (default), `team`, `cloud` | `local` holds one team. `team` holds many teams under a multi-team license and meters usage. `cloud` is the hosted service. |
| `--store` | `sqlite` (default), `postgres` | Where state lives. `postgres` reads the `pg-url` credential. |
| `--external-url` | an `https` URL, an `http` URL on loopback or a Kubernetes Service (`*.svc`), or empty | The origin runners, OIDC tokens and GitHub Actions workflows name. Runners accept the same addresses. |
| `--payment-mode` | `test`, `live` or empty | Which Stripe credentials settle payments. Test can switch once to live; live cannot switch back to test. `--billing-url` needs it, so the controller settles every payment it opens. |

Configuration is validated before startup creates the home directory, credential
epoch or store. This includes sign-up mode, Google sign-in and callback URLs,
OIDC keys, storage URLs and download signing configuration.

Startup refuses, before it opens the store or writes any setting, when:

- `--deployment=team` or `cloud` has no license, or the license does not verify,
  has expired or does not grant multi-team;
- a `local` deployment has a license that grants multi-team, or one that does not
  verify;
- `--store=postgres` has no `pg-url`, a `pg-url` is present under `--store=sqlite`,
  or `--deployment=cloud` is not on PostgreSQL;
- `--deployment=cloud` has no `--external-url`, or a `cloud` limits profile runs
  under another kind;
- any other flag is invalid, or `--addr`, `--trusted-proxy-addr` or
  `--metrics-addr` cannot be bound. Every listener is bound before the store is
  opened. The bootstrap seed is written after configuration checks pass. Payment
  mode, deployment identity and free team slots commit together only after the
  deployment record is written successfully. A failed database commit restores
  the previous deployment record.

A license that expires while the controller runs does not change the
deployment. Metering, the free tier and sign-in keep working, and
`GET /api/v1/operator/health` reports `degraded` with a `license: expired`
problem while the controller logs an error every hour. The next start refuses until the
license is renewed.

`GET /api/v1/health` answers without a credential and reports liveness and
readiness only: `{"status":"ok","auth":"enabled"}`, or HTTP 503 when the
database is unreachable. License, secret rotation, bucket, database size,
egress and GitHub App state are on `GET /api/v1/operator/health`, which
requires `operator.limits` or an operator console session.

Without `--external-url`, the GitHub runner binding routes answer
`capability_unsupported` instead of handing out a workflow that points at
whatever host name the request used.

### Controller credentials

`sparkwing-controller` reads every secret from one directory, named with
`--credentials-dir`, holding one file per credential under a fixed name. A file
that is absent leaves the feature it guards off, and a file that is present
but empty or only whitespace stops startup, naming the file. GitHub App and
GitHub OAuth credential errors instead disable those features and appear in
operator health and doctor (see [GitHub App configuration](github-app.md#operator-configuration)). A file whose name
is not in the table below also stops startup, so a misspelled `pg_url` cannot
leave the controller on an empty SQLite store. A `.previous` or `.published`
file without its current key stops startup too, except for the optional GitHub
App webhook secret, which disables the App. There is no environment or
flag form of any of them. The chart projects its Secret values into this
directory, and `controller.credentialsSecret` names a Secret whose keys are
these file names, mounted whole.

| File | Holds | Without it |
|---|---|---|
| `pg-url` | PostgreSQL connection string for the state store | `--store=postgres` refuses to start |
| `secrets-key` | Key stored secrets and run argument values are sealed under, 32 raw bytes or their base64 | SQLite generates `secrets.key` beside the store; PostgreSQL refuses every secret write and stores run argument values, including secret defaults, unencrypted. See [Security](security.md#secrets-at-rest) |
| `credential-epoch` | Live bearer and session epoch, when kept beside `secrets-key` | created on startup; preserve the latest value through a restore |
| `secrets-key.previous` | Key values were sealed under before `secrets-key`, during a rotation | one key |
| `bootstrap-admin-token` | First admin token, stored before the controller serves requests | no token is provisioned |
| `license` | Signed multi-team license | `--deployment=team` and `cloud` refuse to start |
| `oidc-key`, `oidc-key.published` | OIDC signing key and the extra key the key set publishes | no ID tokens; see [OIDC](oidc.md) |
| `google-client-secret`, `github-client-secret` | OAuth client secrets for sign-in | no sign-in with that provider |
| `github-app-key`, `github-app-webhook-secret` | GitHub App private key and webhook secret | no GitHub App |
| `github-app-webhook-secret.previous` | Previous webhook secret accepted during a rotation | only the current secret verifies deliveries |
| `cloudfront-key` | CloudFront signing key | no signed CloudFront downloads |
| `billing-token` | Bearer for the hosted checkout service | `--billing-url` refuses to start |
| `stripe-api-key` | Stripe API credential matching `--payment-mode test` or `live` | a configured payment callback refuses to start |
| `stripe-webhook-secret` | Signature key for `/webhooks/stripe` | a configured payment callback refuses to start |

Credential targets must be regular files owned by the process user or root,
with no group or other write bit. Symlinks are accepted when their resolved
target stays inside the configured credentials directory, including Kubernetes
`..data` projections. Escaping links and writable targets stop startup. On
Windows, targets must belong to the process user, LocalSystem or local
administrators, and their ACL must grant no write access to other principals.
Use `0700` directories and `0600` files for private local storage. Kubernetes
projected volumes can use `defaultMode: 0400`.

The controller writes `credential-epoch` beside `secrets-key`, or beside
`state.db` when no credentials directory is configured. If credentials are
read-only, set `--credential-epoch-dir` to a separate persistent writable
directory. Use the same flag for startup and every restore command. The
controller restricts that directory to its owner and applies the credential
file checks above to the epoch. On a pod volume whose root is setgid under one
of the controller's own groups (the pod's `fsGroup`), it keeps that group's
access, and the epoch file may be group-writable by that group. The Helm chart always mounts a dedicated,
retained PVC at `/var/lib/sparkwing/credential-epoch` and selects it with this
flag, including when `/data` uses `emptyDir`, and sets the pod's
`fsGroupChangePolicy` to `OnRootMismatch` so the kubelet does not relabel the
volume on every mount.

The database records the epoch it was first served under. A controller whose
`credential-epoch` file is missing, moved or replaced refuses to start and names
the file, rather than ending every session, API token and runner credential.
Copy the original file back, or run `sparkwing-controller restore prepare
--sign-out-everyone` to end them on purpose.
Preserve the latest epoch when
restoring a database. Retain its volume independently of database backups.
Declared restore preparation holds schedules until operator acknowledgment and
cancels restored unfinished scheduled runs. A normal restore keeps sessions,
tokens, runner credentials and schedule consent valid. Keep the controller's
audit log stream outside the database so revocations, member removals and
demotions since the backup can be reapplied by identifier and team. Session
logout and replacement lines include the revoked session digest, account and
team, independently of the account signing in.
Use `restore prepare --sign-out-everyone` for security incidents such as a stolen
database or leaked keys. It rotates the epoch, invalidates earlier credentials
and API/local schedule consent, and requires a fresh `bootstrap-admin-token`
seed and reissued credentials. See [Backup and restore](backup-restore.md#restore).
Payment recovery is manual; follow the operator runbook kept outside this repository.

Controller log messages and attribute values, including nested groups and errors,
replace Sparkwing credential shapes with `[credential:<digest>]` fingerprints
before writing to stderr or telemetry. Public token prefixes remain readable.

### Client addresses behind proxies

Set `--trusted-proxy-cidrs=10.0.0.0/8,2001:db8:ffff::/48` to the networks of
proxies that connect to the controller. The full chart takes the same networks
as a list in `controller.trustedProxyCIDRs`. The empty default ignores
`X-Forwarded-For`.

The controller accepts that header only when its TCP peer belongs to a configured
network. It walks the chain from right to left across trusted proxies and uses
the first untrusted address for request logs and per-IP limits. Proxies must
append the address they observed or replace the header with their verified
chain. Trust only proxy networks because every address in those networks can
assert a forwarded client. Malformed hops in the trusted portion fall back to the TCP peer.

On Kubernetes, prefer a dedicated listener over a CIDR when ingress pods share
an address range with other pods, as they do on a VPC-wide pod network. Set
`controller.trustedProxyListener.enabled` and a
`controller.trustedProxyListener.namespaceSelector` that names the ingress
controller's namespace. The chart passes `--trusted-proxy-addr`, routes the
Ingress to that port and adds a NetworkPolicy that admits only the selected
ingress pods to it. Requests on that port key per-IP limits and request logs on
`X-Real-IP`, so the ingress must overwrite that header with the peer it observed.
Another NetworkPolicy that allows all ingress to the controller defeats the fence.
The fence holds only on a CNI that enforces NetworkPolicy, and it cannot
separate an ingress controller that runs with `hostNetwork`, because its
traffic arrives from the node address rather than a pod in the selected namespace.

### Outbound source clones

When the controller or a shared runner clones a tenant's repository, it
resolves the host once, refuses any address inside the local network and makes
git connect to the address it checked. HTTPS pins the address with
`http.curloptResolve`; ssh pins it with `HostName` and verifies the host key
under the repository's name. An operator `HTTPS_PROXY` or `ALL_PROXY` in the
controller's environment bypasses the pin, because the proxy resolves the name
itself; restrict such a proxy's destinations at the proxy. Clones the owning
user runs locally keep their ssh configuration, agent and `Host` aliases.

### Signed downloads through CloudFront

For object-store downloads through a public ingress, configure the controller
with a CloudFront distribution domain, trusted key pair ID, and private key.
The selected storage backend verifies the object before the controller signs
a download. Public ingress and in-cluster requests use that same authorization
boundary. Native backend and ingress configuration still need integration proof.
Pass `--cloudfront-domain` and `--cloudfront-key-pair-id`, then put the
signing key in the `cloudfront-key`
[credential](#controller-credentials). Keep it out of Helm values, command
arguments, and logs. The distribution must serve the private data bucket through its origin
access control configuration.

The controller returns a 60-second CloudFront URL for data and artifact requests
arriving through the public ingress. Its policy restricts the URL to its expiry. Any client holding the URL can
download during that lifetime. If the link expires, rerun the command to request
a fresh link. Requests through the in-cluster Service receive a regional S3 URL instead, so runner pods in the bucket's region can use the S3
gateway endpoint. Without an S3 bucket, the standalone controller opens filesystem storage in
its home directory's `data` directory and mounts signed data and log transfers.
It uses `--external-url` when set, otherwise its listener address. Wildcard
listeners require `--external-url` pointing at an address runners can reach;
startup refuses them without it. The key that signs these URLs is kept in `$SPARKWING_HOME/data-signing.key`,
so a restart does not invalidate transfers in flight. Filesystem storage needs
no CloudFront signing keys.
Controller embedders configure authenticated data routes through
`WithDataController`. Host storage bindings need separate wiring. See
[Data downloads](api.md#data-downloads) for route behavior.

### Storage class

When you deploy sparkwing in-cluster (Helm chart at `charts/sparkwing-full`),
the controller provisions a PersistentVolumeClaim for its state DB. A PVC
that omits `storageClassName` falls back to the cluster's default
StorageClass; on clusters without one (some bare-metal kubeadm installs,
fresh kind clusters with the local-path provisioner not installed, etc.)
the PVC sits `Pending` indefinitely with no clear error.

Start from the [Cloud values example](../charts/sparkwing-full/examples/cloud.yaml)
and prepare `my-values.yaml` with compatible image repositories/tags and existing
credential Secret references. For a PVC-backed process home, select its class:


```bash
helm install sparkwing ./charts/sparkwing-full -f my-values.yaml \
    --set controller.storage.type=pvc \
    --set controller.storage.pvc.storageClassName=gp3
```

Common values: `gp3` (EKS), `standard-rwo` (GKE), `managed-csi` (AKS),
`standard` (kind/minikube with the default local-path provisioner).

### PostgreSQL state

Sparkwing Cloud runs its controller state on PostgreSQL. Self-hosted installs
keep SQLite by default. To use PostgreSQL, create a Secret whose value is a DSN
and configure the chart to read it:

```bash
kubectl -n sparkwing create secret generic sparkwing-database \
    --from-file=dsn=/private/path/database-dsn

helm upgrade --install sparkwing ./charts/sparkwing-full -f my-values.yaml \
    --set controller.store=postgres \
    --set controller.databaseSecret.name=sparkwing-database \
    --set controller.databaseSecret.key=dsn \
    --set controller.storage.type=emptyDir
```

The chart passes `--store=postgres`, and the controller reads the Secret as its
`pg-url` credential. With `controller.storage.type=emptyDir`, `my-values.yaml`
must also set `controller.dataStore.s3URL`; the chart refuses an ephemeral
`/data` that would hold blobs whose records outlive it. Keep the DSN out of Helm
values and command arguments. Initialize and verify the PostgreSQL data before
starting the controller against it.

Filesystem node outputs use signed URLs on the controller. Set
`controller.externalURL`, which the chart passes as `--external-url`, to the
address runners use to reach the controller. The chart refuses to render without
an external URL when the controller keeps its data on the filesystem. Uploads
and downloads use the signed URL's authority and carry no runner token.

Working-tree source bundles use the source-bundle authority and upload contract.
Native intake and bundle ownership remain integration requirements. The bundle
can seed acquisition, which still verifies the sealed commit.

### Backups and upgrades

[Backup, restore, and upgrade](backup-restore.md) covers database and key backups,
restore drills, controller-first upgrades, schema-safe rollback and Cloud recovery.
Use the restore acceptance checks before resuming work.

## Add workstation capacity

Shared runners, personal machines and reserved-pool launchers all require an
independent account session. A `team.admin` bearer, a token-derived browser
session and the deployment bootstrap token cannot substitute for it. Shared
runner and launcher enrollment also require current team administration.

To offer your own workstation for your runs, approve the enrollment in a
browser. The profile needs only the controller URL:

```bash
sparkwing runners add --profile prod --runner my-laptop --personal --team support-test
```

The command prints a code and the controller's `/device` page. Sign in to the
console, type the code, check the runner name, team and grants, and approve;
the runner credential is issued under your account. Shared runners, reserved
pools and launchers need the session pipe below. See
[device sign-in](auth.md#device-sign-in). `sparkwing login` signs the CLI itself
in the same way.

### Shared team capacity

A Cloud team admin can enroll shared capacity without controller-pod access.
Use a dedicated browser session because enrollment logs that session out on
success or failure. Do not use the browser session that approved your CLI login:
logging it out also ends the CLI token it issued.

1. In a separate private browser window, sign in to your Cloud console with
   your identity provider, rather than a CLI token. Select the team that will
   own the runner. Your account must currently have team administration.
2. Open browser developer tools. Under Application (Chrome) or Storage
   (Firefox), find Cookies for the console origin and copy the value of
   `__Host-sw_session`. This is a credential. Keep it out of shell history,
   files and logs. Leave this window open until enrollment finishes.
3. On the Linux machine to enroll, save a URL-only profile if you do not already
   have one. Replace the example controller URL with your Cloud API URL:

   ```bash
   sparkwing profiles add --profile work --controller https://api.sparkwing.example --no-probe
   ```

   This saves the connection without verifying access. Enrollment authenticates
   with the independent session, rather than a profile bearer.
4. In Bash, paste the session at the hidden prompt and pipe it to enrollment:

   ```bash
   read -r -s -p 'Dedicated account session: ' enrollment_session
   printf '\n'
   printf '%s\n' "$enrollment_session" | sparkwing runners add \
     --profile work --runner build-box --session-stdin \
     --repos github.com/acme/repo --service-user sw-ci
   unset enrollment_session
   ```

   The team you selected in the browser session owns the runner; enrollment
   with `--session-stdin` takes no `--team`. Replace the repository with yours.
   Repeat `--repos` for repositories that trust one another. Omitting `--personal`
   makes this shared team capacity. `--service-user sw-ci` uses a dedicated OS
   account and requires sudo. It keeps jobs away from your login user's SSH
   keys and cloud credentials. Prefer this on a teammate's daily workstation.
   On a dedicated OS account supervised separately, replace `--service-user
   sw-ci` with `--no-service` and run your supervisor under that account.
5. The CLI obtains the session's CSRF proof, enrolls the runner, saves its
   private credential and configuration, installs the service, and attempts
   logout. Close the private browser window after completion. If proof lookup
   or logout fails, sign out there to end the dedicated session. Check capacity
   on the console's **Team > Machines** page, or run `sparkwing login --profile work` and
   then `sparkwing runners list --profile work`.

Repository scopes permit jobs and secrets from those repositories. Every process
running as the service's OS user can forge a CI pass, so share capacity only
with people the team trusts to bypass its required checks. See
[session lifecycle](auth.md#browser-session-lifecycle) for expiry and logout.
A `local` deployment does not support account sessions.

### Operator enrollment recovery

Operators of a self-hosted controller can obtain a break-glass session inside
its serving pod. Cloud customers use the dedicated-session path above. Use an
existing team administrator's account ID:

```bash
kubectl -n sparkwing exec deployment/sparkwing-sparkwing-full-controller -- \
  sparkwing-controller admin session --operator ACCOUNT_ID --team support-test \
  --reason 'Enroll build machine' --output plain | \
  sparkwing runners add --profile prod --runner build-box --session-stdin \
    --repos github.com/acme/repo --no-service
```

Pod access is the break-glass credential. The command uses the serving
controller's store, encryption keys and credential epoch. It creates no account
or membership. `--output plain` emits the raw session to stdout and an audit
line without the session to stderr. The initial expiry is 15 minutes. A durable
`session.break_glass` audit row records the account and team. Enrollment renews
the session, then attempts logout on success or failure. If proof lookup or
logout fails, the session remains live until expiry or revocation. Keep its
output private.

For a reserved-pool launcher, use the same pipe with:

```bash
sparkwing runners add --profile prod --runner deploy-launcher --session-stdin \
  --repos github.com/acme/repo --reserved-for deploy --launcher
```

To offer a machine only to your own runs, add `--personal` to an enrollment.
Members may approve their own personal machines when `members_can_add_machines`
is enabled. Personal capacity is bound to that
account, and the controller checks ownership when matching runs. Cloud-routed
runs can prefer your registered machines before using Cloud pools. Omitting
`--personal` enrolls a team runner. Repository filters, capacity settings and
service installation work the same way for both. JSON output includes `personal`
alongside the runner name.

The CLI checks local prerequisites before minting a runner credential. It writes
that credential to a private file under `runner.credentials_dir`, then updates
the `runner` section of the complete machine file. Labels, repository patterns
and platform observations grant no authority beyond the controller's enrollment.

`--repos` scopes a runner to repository-proven runs. An uploaded run's remote
name cannot route it onto that runner. Personal machines and here hosts cannot
claim repository-proven runs, even when the owner presses run-now or selects a
burst `machines` step. Shared runners or Sparkwing Cloud execute those runs.

`--label` and `--repos` accept repeated values. `--no-service` writes the
configuration for a machine supervised separately. `--force` permits replacing
an enrollment. A configuration or service-install failure revokes the newly
minted credential and removes only newly created files. Failed replacement
restores the previous section without overwriting concurrent changes. Output
contains metadata, never the bearer.

Retire an enrollment with:

```bash
sparkwing runners delete --profile prod --runner dev-laptop
```

Removal validates its controller and credential kind before stopping the service
and revoking authority. A failed or unconfirmed revocation is an error.

GitHub Releases also contain `sparkwing-runner` binaries for amd64 and arm64
on macOS, Linux, and Windows (Windows asset names end in `.exe`). Before
registering or restarting a downloaded runner, inspect its embedded identity
without contacting the network:

```bash
sparkwing-runner version -o json --offline
```

The record names the runner binary, release version, target platform, and any
VCS provenance embedded by the Go build. The runner does not yet download or
replace its own executable; update the service binary through the same installer
or service manager you used to install it.

Runner service definitions run `sparkwing-runner start --config PATH` in the
foreground. Linux uses a systemd user service. macOS uses a launchd agent.
A clean SIGTERM or interrupt of `start` or `warm` exits 0 after shutdown. This
includes cancellation during source acquisition and SDK setup, even when a
dependency reports a cancellation or deadline error. Compiler shutdown keeps external termination and real process failures visible; only an owner-attributed termination counts as cancellation. Cancellation without a
shutdown signal, or a separate runtime or cleanup failure, still exits 1.
The service file names an existing machine configuration and contains no
credential. The duplicate shell enrollment installer has been removed.

Enrollment records the shell's PATH in the service file. When Go is available,
it prepends the installed toolchain's `GOROOT/bin`, resolved with
`GOTOOLCHAIN=local go env GOROOT`, so version-manager shims do not depend on the
service's working directory. Enrollment does not download Go. Install Go before
enrolling a runner that builds Go pipelines. To refresh an existing service's
PATH, repeat `runners add --force` with the same enrollment options from a shell
that can run Go.

Windows enrollment prints manual supervision steps rather than
installing a login service. See [runner reference](cli-runners.md) and
[machine settings](machine-config.md).

### Shared runners and pool trust

An unclaimed-work notice for unverified work explains the reserved-pool remedy:
push to the repository's default branch through the GitHub App to establish
verified default-branch work, or select a pool without reserved secrets and
start a new run. Naming the default branch on an uploaded run does not verify it.

A runner's credential fixes which runs it accepts:

- A runner that holds a pool with a secret reserved to it takes only runs from
  a verified push to the repository's default branch. Pull request, feature
  branch, manual and scheduled runs wait for another runner.
- Any other runner takes any run its repository patterns and labels admit.
- A team admin sets a runner's trust class when registering it:

  ```bash
  sparkwing runners add --profile prod --runner deploy-1 \
    --repos github.com/acme/repo --session-stdin --trust=verified-default
  ```

  `--trust=verified-default` applies the restriction to a runner without
  reserved secrets, and `--trust=any` lifts it from a pool with reserved
  secrets. Pools holding reserved secrets still require a launcher with
  `--trust=any`. The class is stored with the runner's credential, so the
  runner, or anyone holding its token, cannot change it.

For a verified-default pool, enroll a launcher-only credential with
`--session-stdin --reserved-for deploy --trust verified-default --launcher` on `runners add`.
On Kubernetes, set `launcher.enabled=true` and reference that credential in
`launcher.tokenSecret` in the runner bundle chart. The server requires launcher credentials for verified-default pools and for
every pool holding reserved secrets, including with `--trust=any`. Pool and trust settings live on the
credential. A pipeline's `requires: [pool=deploy]` in `sparkwing.yaml` also
constrains planning, so the launcher can claim both the plan and its jobs.
`.Requires("pool=deploy")` in pipeline code pins one job.
The launcher runs each plan, evaluation and job claim in a fresh pod through the
same admission policy, bootstrap exchange and quarantine as Cloud.
Only the launcher mounts the pool credential. Each job receives a one-time
bootstrap, its own scratch storage and no persistent cache volumes. Self-hosted
pool claims consume no Cloud credits. See the [runner chart](../charts/sparkwing-runner-bundle/README.md)
for enrollment and node prerequisites.

On plain machines (VMs and bare metal), pipeline code runs under the runner's
Unix uid and can read its credential, rewrite its caches, inspect concurrent
jobs and leave files or processes for later claims. A trust class restricts
admission; it does not isolate jobs. Keep machines that serve untrusted branches
apart from pools that hold deployment secrets. GitHub documents the same risk
for [persistent self-hosted runners](https://docs.github.com/en/actions/reference/security/secure-use#hardening-for-self-hosted-runners).

A cached pipeline binary runs only as a private copy whose bytes matched the
digest recorded when it was compiled. Jobs on a shared runner run under the
runner's account and can rewrite both the binary and its digest, so the check
catches corruption rather than tampering on a persistent machine runner. Builds
on a host the run's owner does not own set
`GOENV=off`. A run's submitted environment reaches the runner only under names
the runner's own `run.submit_env_allow` lists; see
[machine settings](machine-config.md).

### Operate the service

On macOS:

```bash
tail -f ~/.sparkwing/runner.log
launchctl list | grep sparkwing
launchctl unload ~/Library/LaunchAgents/com.sparkwing.runner.plist
launchctl load ~/Library/LaunchAgents/com.sparkwing.runner.plist
```

On Linux:

```bash
journalctl --user -u sparkwing-runner -f
systemctl --user status sparkwing-runner
systemctl --user stop sparkwing-runner
systemctl --user start sparkwing-runner
```

Enable lingering with `loginctl enable-linger $USER` if the Linux runner must
remain active after logout.

### Troubleshooting

**The runner returns `401 unauthorized`.** Confirm that `agent-token` under
`runner.credentials_dir` holds a live controller credential. Restart the runner
after replacing that file because it retains the credential read at startup.

**The runner does not claim work.** Confirm that the pipeline was remotely
triggered and that the runner can reach the configured controller.

**A private repository cannot be cloned.** Check the sealed source location,
live claim, repository permission and source-release audit. A team
credential reaches only shared runners and Cloud work, never a personal machine. See [team git credentials](git-credentials.md).

**A Docker step fails.** Docker is a pipeline dependency, not a Sparkwing
service requirement. Install and start Docker only on machines assigned jobs
that invoke it.

## Object storage

The final storage path uses controller-authorized signed `/data` transfers and
logical records. It has no cache pod, Git mirror proxy or cache-service token.
The storage owner selects filesystem or object storage and verifies bytes before
publication. Local pipeline binaries stay in the machine's binary cache.

Native backend and deployment wiring remains an integration requirement. See
[data uploads](data-uploads.md) and [caching](caching.md).

## Bound storage growth

A single-team controller (deployment kind `local`) keeps every run until an
operator sets `run_retention_days`. A multi-team controller (deployment kinds
`team` and `cloud`) writes a 90-day `run_retention_days` when it starts and
finds the setting unset. An explicit operator value, including zero, survives
restarts. Node metrics have their own retention window.

As the local controller's OS owner, set retention from the CLI. The write
starts the local controller if needed.

```bash
sparkwing operator object-store set-retention --run-retention-days 30 --node-metric-retention-days 14
sparkwing operator object-store show-settings -o json
```

Supply either flag to change only that window. Use `--profile NAME` with
a deployment administrator credential for a remote controller. The workers
read the updated values on their next pass without a restart.

For HTTP clients, read `GET /api/v1/storage` on the local private socket
or `GET /api/v1/operator/object-store` with deployment authority.
`PUT /api/v1/operator/object-store/settings` accepts a local owner on
the private socket or a bearer with the `operator.object_store` grant.
Send `{"retention":{"run_retention_days":30}}` to update only run retention.
Local owners can change the run and node metric windows. Deployment
administrators can also replace the storage settings with a flat request body.

```bash
curl -sS -X PUT "$CONTROLLER/api/v1/operator/object-store/settings" \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"run_retention_days":90,"node_metric_retention_days":14,
       "database_alarm_bytes":8589934592,"default_tier":"free"}'
```

Retention windows use whole days. Zero disables expiration for that window. The hourly
maintenance worker removes expired metrics, records and credentials in bounded batches.
Runs have their own worker: it marks runs that finished longer ago than
`run_retention_days`, then deletes each one's log objects and rows in short
transactions, teams taking turns, and starts the next pass at once while a
backlog remains. A restarted controller finishes the runs an earlier one marked,
and the controller log names the runs each pass marks and why. At most 200 runs
are marked at once, and a run whose deletion fails is retried after a backoff of
up to an hour, so while log object deletes keep failing, as in an object storage
outage, retention stops marking rather than making more runs unavailable.

Run retention keeps, whatever their age: the last finished run and the latest
successful run of each pipeline and branch, runs pinned with
`sparkwing runs pin --run RUN_ID`, runs with claimed work or uploads in progress, any run a live run retries
or replays at any depth, and finished child runs of a live parent. A run being
deleted can no longer be retried.
Financial rows and recorded usage survive run deletion. Metrics expire under
their independent window.

`database_alarm_bytes` sets a warning threshold. Passing it logs a warning and
sets `database.alarm` on `GET /api/v1/operator/health`. Sizes and table names appear only
on `GET /api/v1/operator/object-store` with `operator.object_store`.

SQLite samples allocated pages minus its free pages. Removing data can lower
the sample while the file keeps its size until `VACUUM`. PostgreSQL samples
relation sizes, including indexes.

### Per-team storage quotas

Quotas belong to registered teams. Token principal labels do not select a
quota. `default_tier` supplies limits only when a team has no explicit row.
An empty default leaves those teams unlimited on a self-hosted deployment.
Sparkwing Cloud instead gives them the free tier, or the paid tier once the team
has bought credits ([limits](limits.md#uploads-and-storage-accounting)). An
allowance alone does not set write limits. A zero write limit is unbounded.

Source uploads reserve monthly capacity before a run exists. Intake applies
the committed unique-byte charge to the run and its per-run limits.

Blob upload tickets reserve pending capacity against monthly bytes and per-run
bytes and objects. Commit counts each new blob once. An authorized duplicate
adds no bytes or objects, and a new empty blob counts as one object. Aborting or
expiring a ticket releases its pending capacity. A month's boundary resets the
monthly budget while the run's byte and object totals continue across months.
Deployment default-tier changes apply to the next ticket for teams without an
explicit quota. The first 256 MiB of a run's first prepared pipeline upload from the
Cloud planning owner, and its object, reserve and count nothing against these
limits; later uploads and bytes past 256 MiB count as usual.

The free tier configures a hundred mebibytes per run, a gigabyte per month and a
thousand objects per run. The paid tier configures a gigabyte per run, a hundred
gigabytes per month and a hundred thousand objects per run. Set an explicit
team policy with `PUT /api/v1/operator/object-store/quotas/{team}` with deployment `operator.object_store` authority:

```bash
curl -sS -X PUT "$CONTROLLER/api/v1/operator/object-store/quotas/acme" \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"tier":"paid"}'
```

Monthly reports read each team's usage counters. They are historical usage,
so deleting a run does not lower them. `retained_bytes` measures the team's
unique committed blobs and stored log segments. Multiple references to the
same blob count once. Each team accounts for its own copy.

Output, manifest and memo pointers add no quota usage. Their underlying blobs
consume bytes and objects when a verified upload first commits them.

### Storage allowances

`storage_allowance_bytes` caps the retained byte count used for billing. Zero
leaves that count uncapped. Set it independently of write limits with
`PUT /api/v1/operator/object-store/quotas/{team}/allowance` with deployment `operator.object_store` authority:

```bash
curl -sS -X PUT "$CONTROLLER/api/v1/operator/object-store/quotas/acme/allowance" \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"storage_allowance_bytes":53687091200}'
```

Quota and allowance writes preserve each other's fields. Creating an allowance
for a team without a quota preserves its effective default-tier limits.
[Retained storage billing](auth.md#retained-storage) describes the rate, free
allowance and billing interval.

## Runner recovery during controller rollout

Runners keep retrying claim transport failures and temporary gateway 5xx
responses until their caller stops them. Fresh requests use exponential jitter,
with automatic backoff capped at 30 seconds. Claim polls honor longer
`Retry-After` advice up to five minutes per response.
Uncertain claims are never replayed. After ten minutes without a successful claim
response, the runner logs a warning, repeated at most once every five minutes.
When runner metrics are enabled, `/healthz` is a readiness or monitoring endpoint
for claim availability. It returns HTTP 503 with
`degraded: controller unreachable since T` during that sustained outage, then
returns HTTP 200 after a successful claim response. A fatal claim refusal or
invalid claim response returns HTTP 503 immediately with
`claiming stopped: <error>; draining N held units`. The count decreases as held
units finish. Heartbeat success alone does not clear claim degradation, and a
fatal claim failure does not resume claims. Do not wire this endpoint to process
liveness or restart automation: neither a controller outage nor a claim failure
should kill valid held work.

Held work keeps its execution context and existing lease and authority limits.
A transport outage does not stop claims or start a drain: recovery can claim
children needed by held work. A non-retryable refusal stops new claims, logs one
ERROR promptly, then logs a WARN at most once every five minutes while joining
held work. It returns the original error after that work finishes. There is no
forced drain deadline: valid local work can be unbounded, and a claim-protocol
error must not cancel it. Repair the reported controller or credential problem;
use the degraded state to monitor the stopped claim capacity while work drains.
Explicit stop, idle-exit and claim-lifetime policies retain their existing behavior.

Terminal run acknowledgements retry temporary controller or connection failures
with backoff and `Retry-After` until the caller's award context ends. They keep
the same fenced completion request. Authority loss and other permanent refusals
return immediately. Heartbeat success does not clear claim degradation.
