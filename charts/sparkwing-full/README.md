# sparkwing-full

This chart runs the Sparkwing Cloud controller, dashboard and Cloud launcher.
One controller replica is supported with PostgreSQL or SQLite. The launch offering
is Local and Cloud, with self-hosted runners registering to Cloud. Running your
own controller is outside the launch offering.

## Cloud on EKS

[examples/cloud.yaml](examples/cloud.yaml) is a secret-free input for ArgoCD on
an EKS cluster. It renders the controller, Service, nginx Ingress for
`api.sparkwing.dev` and `console.sparkwing.dev`, launcher Deployment, the
`sparkwing-cloud-jobs` namespace with its customer ServiceAccount, RBAC, Job egress
policies and admission policies. It uses
the existing `sparkwing-database` Secret's `dsn` key for RDS PostgreSQL.

Replace the image coordinates, example digests, AWS role ARN, bucket/domain,
public OAuth/App IDs, CloudFront public key ID and operator account ID before
syncing. Every enabled image requires **both repository and tag**. `appVersion`
is metadata. The launcher also requires SHA-256 digests for its Job runner and
DinD images. The example's repeated `a`/`b` digests are render fixtures, not
published artifacts. Build the controller, launcher and Job runner from the same
revision. The launcher uses the runner image and invokes `sparkwing-runner launch`.

```sh
helm template sparkwing ./charts/sparkwing-full --namespace sparkwing \
  -f ./charts/sparkwing-full/examples/cloud.yaml
helm upgrade --install sparkwing ./charts/sparkwing-full --namespace sparkwing \
  -f ./charts/sparkwing-full/examples/cloud.yaml
```

The source chart includes its runner-bundle dependency. After editing that bundle,
run `helm dependency update --skip-refresh ./charts/sparkwing-full` and commit the
new tarball and lockfile. No Helm repository is required. ArgoCD can use this
source chart path and the values file directly. Provision ExternalSecrets before
the Deployments consume them, using sync waves or separate applications.

## Deployment and store

Two values declare what the controller is, and the chart passes them as flags:

| Value | Choices | Flag |
| --- | --- | --- |
| `controller.deployment` | `local` (default), `team`, `cloud` | `--deployment` |
| `controller.store` | `sqlite` (default), `postgres` | `--store` |

`local` is a single-team self-hosted controller, `team` a licensed multi-team
self-hosted one, and `cloud` the hosted service. The controller refuses a
multi-team `license` outside `team` and `cloud`, refuses `team` and `cloud`
without one, and refuses `controller.limitsProfile` `cloud` or `cloud-free`
outside `cloud`. `sqlite` keeps `state.db` under `/data`; `postgres` reads the
`pg-url` credential. The render refuses `controller.databaseSecret.name` without
`store: postgres`, `store: postgres` with neither `databaseSecret.name` nor
`credentialsSecret.name`, and `deployment: cloud` without `store: postgres`.

`values.schema.json` closes every mode value to its choices:
`controller.deployment`, `controller.store`, `controller.storage.type`,
`controller.limitsProfile` and `controller.image.pullPolicy`. The ingress,
listener, ServiceAccount and volume-permission switches must be booleans. A
typo such as `storage.type: PVC` fails the render and names the field rather
than falling back to an ephemeral `/data`.

## Credentials and bootstrap

The controller Pod and ServiceAccount disable Kubernetes token automount because
the controller uses no Kubernetes API permissions. The launcher uses a separate
ServiceAccount with the token and RBAC needed to manage Jobs and node reservations.

The credential epoch uses a dedicated retained 1Mi PVC, mounted at
`/var/lib/sparkwing/credential-epoch`. The chart passes this writable path as
`--credential-epoch-dir`, so credentials can stay in a read-only Secret
projection. This PVC exists with either store and with either `/data` storage
type. It uses `controller.storage.pvc.storageClassName`, or the cluster default
when empty. The volume-permissions initializer gives the controller ownership;
the controller restricts the directory to `0700` before using it. If
`volumePermissions.enabled=false`, provision the volume with that ownership.

Retain this PVC across pod replacement, uninstall, and database restores.
Never roll this volume back with the database. Recovery is manual; follow the
operator runbook kept outside this repository.

Secrets are mounted as files under `/etc/sparkwing/credentials`. They never become
controller or launcher arguments or environment values. Create them in the release
namespace. [examples/external-secrets.yaml](examples/external-secrets.yaml) maps
SSM parameters through an existing `aws-ssm` ClusterSecretStore. Change its store
name and parameter paths to match the cluster. Its API version must be served by
the installed External Secrets CRDs.

| Value | Existing Secret | Secret key | Mounted file |
| --- | --- | --- | --- |
| `controller.databaseSecret` | `sparkwing-database` | `dsn` | `pg-url` |
| `controller.bootstrapAdminToken` | `sparkwing-bootstrap-admin` | `token` | `bootstrap-admin-token` |
| `controller.secretsKey` | `sparkwing-secrets-key` | `key` | `secrets-key` |
| `controller.credentialsSecret` | `sparkwing-credentials` | file-named keys below | each key keeps its name |
| `sparkwing-runner-bundle.launcher.tokenSecret` | `sparkwing-launcher-token` | `token` | `agent-token` |
| `sparkwing-runner-bundle.launcher.budgetStateSecret` (optional) | `sparkwing-budget-state` | `state` | `budget-state` |

The bootstrap seed must contain 32 cryptographically random bytes. The controller
refuses constant-byte placeholders, including files left mounted on an initialized
store. Replacing that file with a random seed cannot reopen the bootstrap gate.
Rotate or revoke any live weak credential and remove the mounted file before
upgrading; see [the recovery guide](../../docs/auth.md#weak-bootstrap-credential-recovery). Generate the seed and encryption key outside
Helm, with private files:

```sh
(umask 077 && printf 'swk_%s' "$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')" > /tmp/sparkwing-bootstrap-admin)
(umask 077 && openssl rand -base64 32 > /tmp/sparkwing-secrets-key)
kubectl -n sparkwing create secret generic sparkwing-bootstrap-admin \
  --from-file=token=/tmp/sparkwing-bootstrap-admin
kubectl -n sparkwing create secret generic sparkwing-secrets-key \
  --from-file=key=/tmp/sparkwing-secrets-key
```

The chart always passes `--require-auth`, so the controller refuses to start
without a live administrator or a bootstrap seed. A fresh install needs
`controller.bootstrapAdminToken` or `bootstrap-admin-token` in
`credentialsSecret`. The controller seeds the gated bootstrap administrator
from it before serving requests. Use the seed to provision the first real
deployment administrator through operator credential management. That transaction
revokes the seed and its descendants. After that handoff the seed Secret may be removed.
A valid consumed seed left mounted whose digest still matches only logs a warning to
remove the credential and does not stop the controller.

Create the launcher service credential under the real administrator, with
`claims.launch`, and store its one-time output in `sparkwing-launcher-token`:

```sh
sparkwing operator tokens create --type service --principal launcher \
  --scope claims.launch --profile prod
```

Keep token output out of values files and Git. The launcher waits for its Secret
until it exists. A two-stage first install can set
`sparkwing-runner-bundle.launcher.enabled=false`, provision the service credential,
then enable the launcher. Restarts use the persisted administrator in RDS.

`credentialsSecret` accepts these file-named keys. The controller refuses to
start on any other file name in its credentials directory:

| Key | Purpose |
| --- | --- |
| `license` | Enables the multi-team Cloud deployment |
| `github-client-secret` | GitHub OAuth/App client secret |
| `google-client-secret` | Google OAuth client secret |
| `github-app-key` | GitHub App private key in PEM format |
| `github-app-webhook-secret` | GitHub App delivery HMAC secret |
| `github-app-webhook-secret.previous` | Previous delivery HMAC secret during rotation |
| `cloudfront-key` | CloudFront signing private key in PEM format |
| `oidc-key` | OIDC signing private key |
| `oidc-key.published` | Previous OIDC public key during rotation |
| `billing-token` | External billing service credential, when configured |
| `stripe-api-key`, `stripe-webhook-secret` | Stripe credentials with `controller.extraArgs: [--payment-mode=test]` or `live` |
| `pg-url`, `bootstrap-admin-token`, `secrets-key`, `secrets-key.previous` | Optional bundled alternatives to individual Secret references |

Use each fixed file name once. Leave bundled database/bootstrap/encryption keys
out when separate references supply them. A PostgreSQL Cloud controller needs the
current encryption key at startup. Back it up with the database. For key rotation,
mount the old key through `controller.secretsPreviousKey`, set the new
`controller.secretsKey`, re-encrypt every team's values with
`sparkwing operator secrets rotate` after every replica restarted, then remove the
previous key once `sparkwing operator secrets rotate --verify` reports
`previous_key_only: 0` and nothing unreadable. See [rotating the secrets key](../../docs/security.md#rotating-the-secrets-key). Do not replace an existing key without retaining it for reads.
Helm cannot inspect a Secret's keys. The controller validates their contents.

## S3, CloudFront and sign-in

`controller.dataStore.s3URL` configures the controller-owned `/data` object
backend through `--cache-blob-store`. Set `controller.bucketCeiling.store` to the
same bucket and prefix for multi-team storage accounting. The example uses
`s3://sparkwing-cloud-data/controller`. Every blob, artifact, source bundle,
upload and log key stays under `controller/`; record metadata lives in RDS.
The example uses `controller.storage.type=emptyDir` for the process home at
`/data`, because RDS and S3 hold database and object state. The render fails on
`emptyDir` without `controller.store=postgres` and `controller.dataStore.s3URL`,
and a `deployment: cloud` controller refuses to start without
`--cache-blob-store`; `controller.bucketCeiling.store` measures a bucket and
moves nothing off `/data`. The credential epoch
still uses its dedicated retained PVC.
`controller.storage.type=pvc` remains available for filesystem/SQLite installs.
The example declares `deployment: cloud` and `store: postgres`.

The controller ServiceAccount's IRSA role needs S3 read, write, delete and list
access under `controller/`. Scope object permissions to
`arn:aws:s3:::sparkwing-cloud-data/controller/*` and `s3:ListBucket` to
`controller/*` through its `s3:prefix` condition. Optionally allow
`s3:GetLifecycleConfiguration` on the bucket, which the controller reads once at
startup to warn about a missing rule, and configure lifecycle expiry
rules for `controller/logs/r30/`, `controller/logs/r90/` and every other retention
class in use, each longer than its class (for example 37 and 97 days). The
controller deletes log objects at the class age; the rule is a backstop. Set `AWS_REGION` through `controller.extraEnv`. Configure
CloudFront's origin access to that prefix with an empty origin path, because
signed download paths already include `controller/`. Add its public key to a
trusted key group, set `controller.cloudfront.domain` and `keyPairID`, and mount
the matching `cloudfront-key`. Helm creates neither AWS resources nor TLS certificates.

Set `externalURL` to the API origin and `dashboardURL` to the console origin.
List allowed console callback URLs in `oauthRedirectURIs`. Set GitHub/Google
client IDs under `controller.github`/`google` and their secrets in
`credentialsSecret`. OAuth providers require the multi-team license. Set the
GitHub App webhook URL to **https://api.sparkwing.dev/webhooks/github-app**.
Use the App's numeric ID and slug in `controller.github.appID` and `appSlug`.
`operatorAccounts` is a comma-separated list of account IDs allowed to use the
operator console. The nginx Ingress sends both hosts to the controller Service.
The example references an existing `sparkwing-tls` certificate Secret.

## Cloud node and network prerequisites

The launcher runs on infrastructure nodes with its own Kubernetes identity. Job
code runs in a user-namespaced Pod whose DinD sidecar is root only
inside that namespace, under `sparkwing-customer-job`,
which has no API token or cloud annotations. Do not attach an IRSA role or create
a Pod Identity association for this account. Customer Pods with AWS credential
injections are rejected. Each Job carries `karpenter.sh/do-not-disrupt: "true"`. Jobs tolerate
`sparkwing.dev/dedicated=true:NoSchedule`, and keep
the fixed aggregate 20 GiB scratch budget including DinD.

Each deployment needs one shared Karpenter NodePool per hardware class:

- Set `node-restriction.kubernetes.io/sparkwing-cloud-class` to the requested
  vCPU class, such as `"2"`, and `sparkwing.dev/launcher-namespace` to the
  launcher's Cloud Job namespace. Set `sparkwing.dev/warm-namespace` to the
  dedicated warm namespace holding warm Deployments. Add `sparkwing.dev/dedicated=true:NoSchedule`.
  Start from [the shared NodePool example](examples/shared-nodepool.yaml).
  Keep team labels and team taints out of pool templates. Team creation requires
  no infrastructure change.
- Enable Node authorizer and NodeRestriction. The launcher proves the node's
  NodeClaim UID, node name/provider identity, owning NodePool UID, and matching
  shared class/deployment labels and dedicated taint. A first reservation binds
  the exact protected team label and permanent used-team and used-run labels.
  Clearing a reservation keeps all three. Used nodes never move to another
  team or run. Jobs of the same run may share their node.
- With no vacant Ready node, the launcher creates an unbound `sw-capacity-*` Pod
  selecting only the requested class and deployment. Its resources remain the
  award's resources. Karpenter supplies a node from the shared pool, which the
  launcher then binds. The request remains until reservation or award cleanup.
  A missing class pool ends the unit as `cloud_capacity_unconfigured` and
  refunds the unstarted credit hold. Scaling or exhaustion keeps waiting.
- Use `consolidationPolicy: WhenEmpty` and `consolidateAfter: 10m`, longer than
  the 3-minute award lease, so a node survives a launcher restart until its
  unit is re-awarded. Cap fleet cost with NodePool `limits`.
- Low-priority placeholder Deployments hold warm nodes. Upsizing takes only an
  idle warm node one class larger to avoid a cold start. Operator setting
  `cloud_upsize_enabled` defaults to true. Billing and cgroup limits retain the
  requested class, and cold requests never ask for a larger node.

Set `warmCapacity.enabled=true`, `warmCapacity.namespace` to the launcher's job
namespace and `warmCapacity.databaseSecret.name` to a separate read-only
PostgreSQL DSN Secret. Infrastructure installs KEDA. The chart renders a
low-priority pause Deployment and PostgreSQL ScaledObject per catalog class.
Each volume-free placeholder holds one unused node, using the catalog's CPU, memory and scratch requests; infrastructure must provide enough allocatable resources after system
and DaemonSet overhead. Real jobs evict the placeholder. Placeholders and KEDA resources run in
`sparkwing-runner-bundle.launcher.warmNamespace`, defaulting to
`<release namespace>-cloud-warm`. The DSN Secret must exist there and grant
SELECT only on `warm_pool_desired`. Set `warmCapacity.createPriorityClass=false`
for additional releases sharing the cluster; one release owns the fixed
`sparkwing-cloud-warm` PriorityClass. Helm leaves replica
counts to KEDA on upgrades.

All classes default Off. The operator console's **Warm capacity** page and
operator CLI set Off, Manual count, or Auto minimum/maximum and start target
(default 10s). KEDA reads `warm_pool_desired`; Off requests zero. Auto uses the
higher of half the last 30 minutes' cold-start waits (rounded up) and one more
than current warm capacity when the last hour's median start exceeds target
while a job is waiting for a fresh node, clamped to the operator
minimum/maximum. With no waits it returns the minimum.

KEDA's [PostgreSQL scaler](https://keda.sh/docs/2.18/scalers/postgresql/) reads
the DSN through `TriggerAuthentication.secretTargetRef` parameter `connection`,
so KEDA needs TCP access to the database and to the Kubernetes API. Create the
reader role as the database owner, substituting the password from your secret
store. The view runs with its owner's table permissions, so the role needs
SELECT on the view and nothing else:

```sql
CREATE ROLE sparkwing_warm_reader LOGIN PASSWORD 'REPLACE_FROM_SECRET_STORE';
ALTER ROLE sparkwing_warm_reader SET default_transaction_read_only = on;
GRANT CONNECT ON DATABASE sparkwing TO sparkwing_warm_reader;
GRANT USAGE ON SCHEMA public TO sparkwing_warm_reader;
GRANT SELECT ON public.warm_pool_desired TO sparkwing_warm_reader;
```

Store that role's DSN in the warm namespace under the key named by
`warmCapacity.databaseSecret.key` (default `dsn`). Placeholder containers
receive no database credentials:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: sparkwing-warm-db
  namespace: sparkwing-cloud-warm
type: Opaque
stringData:
  dsn: postgresql://sparkwing_warm_reader:REPLACE_FROM_SECRET_STORE@REPLACE_DB_HOST:5432/sparkwing?sslmode=require
```

Placeholder pods mount no volumes, including ServiceAccount tokens. The launcher
checks the placeholder label, priority class and negative priority, then verifies
the ReplicaSet controller UID and its owning `sparkwing-cloud-warm-<vCPU>`
Deployment. Pod get/delete and ReplicaSet get are bound only in the warm
namespace. Shared pools follow
[examples/shared-nodepool.yaml](examples/shared-nodepool.yaml).

- Nodes need the awarded CPU/memory plus system overhead and at least 20 GiB of
  allocatable ephemeral storage. The example's ceilings are 2 CPU and 8 GiB.
- The cluster must support native sidecars, `PodLevelResources` and
  `admissionregistration.k8s.io/v1` ValidatingAdmissionPolicy (Kubernetes 1.30+).
- Cloud nodes run AL2023 (containerd 2.1 or later) with the kubelet's
  `userNamespaces.idsPerPod` at 262144 and runc's `cgroup_writable = true`,
  set through a nodeadm NodeConfig. idsPerPod must be a power of two when the
  kubelet has no subuid entry. Without writable cgroups dockerd cannot create
  container cgroups. Bottlerocket exposes no `cgroup_writable` setting, so it
  cannot run Cloud Jobs.
- Install the chart's `files/seccomp/sparkwing-dind.json` on every Cloud
  node at `/var/lib/kubelet/seccomp/profiles/sparkwing-dind.json`. The Docker
  sidecar names it as a Localhost profile, so a node without it cannot start
  Job Pods. It is Docker's default profile with the `CAP_SYS_ADMIN` and
  `CAP_SYS_PTRACE` syscalls and `pivot_root` allowed, and io_uring, keyrings and
  `clone3` (ENOSYS) and bpf, perf, userfaultfd, kexec, modules,
  `open_by_handle_at` and `fanotify_init` refused.
- Set kubelet `podPidsLimit` (Sparkwing Cloud uses 32768), so a fork bomb in one Job cannot exhaust the
  node's PIDs, and reserve node disk with `kubeReserved`/`systemReserved`
  ephemeral storage and `evictionHard` on `nodefs`. Each Job's scratch,
  including Docker's data root, is a 20 GiB emptyDir enforced by eviction, so
  the root volume must hold it plus images and the reserves.
- Set `kernel.io_uring_disabled=2`, `kernel.unprivileged_bpf_disabled=1`,
  `vm.unprivileged_userfaultfd=0`, `kernel.kptr_restrict=2`,
  `kernel.dmesg_restrict=1` and `kernel.perf_event_paranoid=3` on those nodes,
  and bound node age (`expireAfter`, AMI drift) so kernel fixes reach them.
- `launcher.dockerImage` is a digest-pinned `docker:<version>-dind` image. The
  Cloud example uses the public ECR mirror because fresh nodes can exhaust
  Docker Hub's anonymous pull allowance. The
  sidecar runs as root of the Pod's user namespace with namespaced `SYS_ADMIN`,
  `NET_ADMIN` and `SYS_PTRACE`, never privileged.
- Jobs run in `<release namespace>-cloud-jobs` (`launcher.jobNamespace`), which
  the chart owns and creates with privileged Pod Security
  (`launcher.createNamespace`). Keep other NetworkPolicies and Pod Security
  labels out of it. Before moving Jobs from an older namespace, drain its Jobs
  and node reservations as the runner-bundle README describes. Its admission policies admit only
  launcher-created Jobs, capacity requests and Job-controller Pods of
  the launcher's exact shape, after every mutating webhook. VPC resource
  controller ENI edits and load-balancer readiness gates pass; AWS credential
  injection does not. Grant no other identity Pod or Job rights there. See
  [runner-bundle](../sparkwing-runner-bundle/README.md).
- Job Pods get a default-deny policy plus `launcher.networkPolicy.egress`. The
  example allows cluster DNS and the internet on every port, and blocks private
  (10/8, 172.16/12, 192.168/16), carrier-grade NAT (100.64/10), link-local
  (169.254/16, covering instance metadata and the Pod Identity agent) and the
  IPv6 equivalents (fc00::/7, fe80::/10). Adapt it for your network.
- The CNI must enforce NetworkPolicy ingress as well as egress. On EKS, enable
  VPC CNI network policy (`enableNetworkPolicy: "true"` in the `vpc-cni` add-on
  configuration). Sparkwing does not test enforcement at runtime; verifying it
  is the operator's periodic check.
- Kubernetes NetworkPolicy allows traffic between a Pod and its own node even
  when that node's IP is in an excluded range. Node-level controls must protect
  this path. Disable kubelet anonymous authentication, enable webhook
  authentication and authorization, and set `readOnlyPort: 0`. Job Pods mount
  no Kubernetes service-account token. A reachable kubelet TCP port alone does
  not establish access to its protected endpoints.

The Cloud example enables `volumePermissions` so the controller owns `/data`
and its epoch volume and can set their private mode to `0700`. `fsGroup: 65534` grants group access but
cannot authorize that mode change on a root-owned emptyDir. The example also
enables `trustedProxyListener` for the `ingress-nginx` namespace, because a
VPC-wide pod CIDR would let any pod in the cluster claim a client address.

Infrastructure Pods carry component `app` labels. Customer Pods carry
`app: sparkwing-job`. Baseline allow-all ingress/egress policies must exclude
customer Pods and the fenced infrastructure components. Keep baseline allow-all
policies out of the job namespace. Chart RBAC
cannot remove privileges granted by other bindings.

The chart's policies select customer Jobs. The controller and launcher keep
their infrastructure networking. Job Pods use their own network namespace.
Pod NetworkPolicy and node-level controls together bound their traffic.
Rendering this chart proves neither EKS feature availability nor network isolation.

## Self-hosted runner pools

Enable `sparkwing-runner-bundle.runner.enabled`, pin its image repository and tag,
set `runner.repos` to its authorized repository patterns, and reference the
registered machine credential through `controller.tokenSecret` in the bundle.
`runner.alsoClaimTriggers` controls trigger claims. `runner.maxConcurrent` limits
concurrent units. `runner.nodeSelector`, `tolerations` and `affinity` schedule pool
pods. Cloud Job team ownership comes from the launcher, not pool runner values.

## Trusted proxies

Set `controller.trustedProxyCIDRs` to a list of the ingress proxy networks,
for example `["10.0.0.0/8", "2001:db8:ffff::/48"]`. The chart passes
`--trusted-proxy-cidrs` to the controller. Its empty default ignores
`X-Forwarded-For`. Request logs and per-IP limits use the first untrusted
address when walking the forwarded chain from the trusted TCP peer toward
the client. Configure the ingress to append its observed peer or replace the
header with a verified chain.

`controller.trustedProxyListener.enabled` adds a second controller port that
reads the client address from `X-Real-IP` (`--trusted-proxy-addr`). The Ingress
routes to it, and a chart NetworkPolicy admits only pods matching
`trustedProxyListener.namespaceSelector` and optional `podSelector` to that
port. Rendering refuses an empty `namespaceSelector`. Baseline policies that
allow all ingress to the controller must exclude it, or they reopen the port. The fence needs a CNI
that enforces NetworkPolicy and does not cover an ingress controller running
with `hostNetwork`, whose traffic comes from the node address.

Projected credential symlinks are accepted only when their resolved targets
stay inside `/etc/sparkwing/credentials`. Targets must be regular files owned
by the process user or root and have no group or other write bit.
