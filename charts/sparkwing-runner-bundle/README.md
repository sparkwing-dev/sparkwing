# sparkwing-runner-bundle

This chart deploys Sparkwing runners in a customer-owned namespace. It connects
to an existing controller. The controller and dashboard are included in the
`sparkwing-full` parent chart.

The chart has no cache server, git mirror or package proxy. Runners acquire source
from the repository and use the controller's signed data paths. Configure a
standard package mirror through `runner.extraEnv` if your deployment needs one.

Set both runner image repository and tag to a compatible build. Both are required.
`appVersion` is metadata and supplies no image fallback.

```sh
helm template sparkwing ./charts/sparkwing-runner-bundle \
  --set controller.url=https://controller.example.com \
  --set controller.tokenSecret.name=sparkwing-token \
  --set 'runner.repos[0]=github.com/your-org/*' \
  --set runner.image.repository=registry.example.com/sparkwing-runner \
  --set runner.image.tag=YOUR_BUILD
```

Enroll the persistent runner as Kubernetes capacity with a team administrator's
[account session](../../docs/self-hosting.md#shared-team-capacity) on stdin:

```sh
sparkwing runners add --profile prod --runner pool-1 --repos 'github.com/your-org/*' --platform kubernetes --no-service --session-stdin
```

Replace existing persistent chart credentials with this enrollment. The platform
stays on the credential through rotation. A runner reports to the controller
that it runs in a pod, and the controller refuses the claims of a credential
enrolled without `--platform kubernetes`, so the runner stops at its first poll
with an error naming this command rather than serving as a plain machine. Create the controller credential Secret
separately. Persistent runners mount it
in their credentials directory, where pipeline code under the same uid can read
it. Verified pools mount it only in the launcher.

The runs this pool takes come from the trust class an admin set when registering
its credential (`sparkwing runners add --trust`), never from the chart. Unset, a
pool holding a secret reserved to it takes only verified default-branch work:
pushes to the repository's default branch and default-branch schedules a team
admin armed. Any other pool takes every trust class, with one exception: a
persistent Kubernetes runner never takes verified default-branch work, even with
`--trust any`. That work runs on a launcher's fresh pod or in Sparkwing Cloud.
`runner.submitEnvAllow` lists the
submitted environment names this pool's jobs receive; empty accepts none. See
[pool trust](../../docs/self-hosting.md#shared-runners-and-pool-trust).

For a pool with reserved secrets, enroll a launcher-only credential:

```bash
sparkwing runners add --profile prod --runner deploy-1 --repos 'github.com/acme/*' --reserved-for deploy --trust verified-default --launcher --session-stdin
```

This skips the persistent runner service and writes the credential to the local
runner credentials directory. Store its `agent-token` in `launcher.tokenSecret`
and set `launcher.enabled=true`. The chart renders the existing launcher in
place of the persistent runner and cache PVC. The credential determines whether
the launcher serves a self-hosted pool or Cloud. Trust and reserved pools come
from the credential, with no matching chart values to maintain.

The launcher grant is exclusive. Its team, repository patterns and reserved
pools constrain every claim. The server refuses persistent runner credentials
on verified-default pools, including pools whose reserved secrets select that
class by default. Replace an existing `nodes.claim` / `triggers.claim`
credential with a launcher enrollment. A pipeline's `requires: [pool=deploy]`
in `sparkwing.yaml` also constrains planning, so the launcher can take both the
plan and job units. `.Requires("pool=deploy")` in pipeline code pins one job.

Supply `launcher.image`, digest-pinned `launcher.jobImage` and
`launcher.dockerImage`, `launcher.cpuCeiling` and `launcher.memoryCeiling`, and
allowed destinations under `launcher.networkPolicy.egress`, as for Cloud below.
An unpinned resource dimension uses the operator's ceiling. Pool claims are
unmetered and use the self-hosted ranking tier. Each claim gets a fresh pod with
only scratch and its one-time bootstrap mounted. The pool credential stays in
the launcher, and no local cache survives a claim. The Cloud node, admission,
quarantine and network prerequisites below apply equally to pool Jobs.

Set `runner.repos` to the repository patterns this machine may fetch, such as
`github.com/your-org/*`. The runner checks this list before hosting each award.
The default empty list admits no repositories. The full chart exposes it as
`sparkwing-runner-bundle.runner.repos`.

Go build and module caches use scratch storage by default. To preserve them across
pod replacements, enable `runner.goCache.persistence`. More than one runner replica
requires a `ReadWriteMany` volume. An existing claim can be selected through
`runner.goCache.persistence.existingClaim`.

The runner has its own ServiceAccount. Its token is not mounted by default
because the runner claims work through the controller and needs no Kubernetes
API access. The chart creates no runner Role or RoleBinding. The launcher owns
Kubernetes Jobs under its separate permissions. The runner ServiceAccount also
disables token automount for Pods that omit the setting. An explicit
`runner.automountServiceAccountToken=true` still enables it on the runner Pod.
Set `runner.alsoClaimTriggers`
to `false` for a pool that should claim only jobs.

Set `launcher.enabled=true` to run a Cloud launcher Deployment. Supply its
`image.repository` and `image.tag`, `tokenSecret`, `jobImage` and `dockerImage`
(each with repository, tag and digest; `dockerImage` is a `docker:<version>-dind` image), plus `cpuCeiling` and `memoryCeiling`.
`controller.url` selects its controller. The launcher token mounts as `agent-token`
in its credentials directory and needs the deployment `claims.launch` grant.
`launcher.serviceAccountName` selects its separate Kubernetes identity. An empty
name generates one from the release. Setting a name with the launcher disabled
provisions only the job namespace, RBAC and admission policies for an externally
managed launcher, which still needs `jobImage` and `dockerImage` and must run as
`system:serviceaccount:<release namespace>:<launcher.serviceAccountName>`, the
only launcher identity the policies admit.
An externally managed launcher's Pod must set `automountServiceAccountToken: true` to mount its API token.
Set `runner.enabled=false` when all work goes through Cloud Jobs.
The launcher reads NodePools with `get` and `list` to distinguish a missing
shared hardware class from scaling or exhaustion. Configure one shared pool per
class and deployment with protected class and launcher-namespace labels and
`sparkwing.dev/dedicated=true:NoSchedule`. The launcher binds the protected team
label and permanent team/run fences on first reservation. Missing class
configuration ends the unit as `cloud_capacity_unconfigured`, refunds its
unstarted credit hold, and returns support@sparkwing.dev with the run ID as a
support reference. Configured pools keep waiting with elapsed time in run status.
`launcher.budgetStateSecret` mounts the Cloud budget breaker flag as
`budget-state`. While it reads `closed`, awards needing a fresh node end as
`cloud_capacity_unavailable` with the same refund and support reference. Leave
`name` empty on clusters without a breaker. The projection is optional, so a
missing Secret or key permits launcher startup with the breaker open.
An award whose capacity Pod already has a node keeps waiting to reserve it.
Breaker failure applies per waiting unit. A run can fail partway through, with
executed units billed correctly and only the failing unit's unstarted hold
refunded. Deploy the controller before or with the launcher. An older controller
returns HTTP 400 for the new `unavailable` field and leaves the award waiting
until the controller is upgraded.

`launcher.networkPolicy.egress` supplies allowed Job destinations alongside the
selecting policy that denies all Job ingress and egress. Nothing needs to reach
a Job Pod. The [Cloud example](../sparkwing-full/examples/cloud.yaml)
and [Cloud prerequisites](../sparkwing-full/README.md#cloud-node-and-network-prerequisites)
describe shared class labels, the dedicated taint, disruption protection, native
sidecars, PodLevelResources and node-level network enforcement.
Cloud Jobs run in `launcher.jobNamespace`, `<release namespace>-cloud-jobs` when
empty, which must differ from the release namespace. The chart owns that
namespace and creates it with privileged Pod Security unless
`launcher.createNamespace=false`. Keep every other NetworkPolicy and Pod
Security label out of it: an additive policy there widens Job egress or ingress.
The chart adds the customer ServiceAccount, launcher Role and egress policies, plus two
ValidatingAdmissionPolicies with Deny bindings selecting only that namespace.
They admit launcher-created Jobs and capacity requests and
Job-controller Pods of the launcher's exact container set, pinned images,
volumes, environment, team placement and labels, judged after every mutating
webhook. EKS region values, VPC resource controller ENI data and load-balancer
readiness gates pass. AWS credential injection, host access, extra capabilities,
service account tokens, ephemeral containers and exec, attach or port-forward
are refused. `nodes/proxy` reaches the kubelet without admission; grant it only
to cluster administrators. The policies read the pinned images from the
ConfigMap `sparkwing-cloud-admission` the chart renders in the job namespace, so
the cluster-scoped policies and bindings do not change when only the images do;
without that ConfigMap they deny every Pod and Job there. The template is
generated from `launcher.AdmissionPolicies` and `launcher.AdmissionParams`; regenerate it with
`GOWORK=off go test ./charts -run TestLauncherAdmissionTemplateIsGenerated -update`.

The launcher refuses to start unless those policies and bindings match its
identity and namespace and the ConfigMap names its images. It checks each Job's award fields (team
placement, node, images and resources) at activation, and each of the Job's
Pods once, on the first pass that sees it. A
mismatch deletes the Job, fails its exact award, cordons the node and deletes
its Karpenter NodeClaim. Nodes keep their first team and run assignment through
reservation cleanup. Do not annotate the customer ServiceAccount with an IRSA
role or create a Pod Identity association for it.

Warm placeholders run in their own namespace, `<release namespace>-cloud-warm`
by default. `launcher.warmNamespace` overrides it and must differ from the
release and customer Job namespaces. Set each shared pool's
`sparkwing.dev/warm-namespace` to that namespace. The chart creates it and grants
Pod get/delete and ReplicaSet get there. Placeholders must be volume-free, with
an apps/v1 ReplicaSet controller whose UID matches and whose Deployment
controller is `sparkwing-cloud-warm-<vCPU>`. Remove any old warm-capacity Role
and RoleBinding from the release namespace.

`launcher.nodeClassName` pins the hardened EC2NodeClass name (`sparkwing-jobs`
by default). Pools must reference that name with group `karpenter.k8s.aws` and
kind `EC2NodeClass`. The launcher never writes NodePools or NodeClasses.

The chart also binds `sparkwing-cloud-capacity-<job namespace>` with Deny and
`failurePolicy: Fail`. For the launcher identity, node updates (including patches)
and NodeClaim deletes require the stored object's `sparkwing.dev/launcher-namespace`
to name this deployment's job namespace, a supported protected Cloud class, and
a nonempty `karpenter.sh/nodepool` label. NodeClaims must lack the team-node
label because the launcher uses shared pools. Operators and Karpenter establish those
labels before the launcher reserves a fresh node. The launcher cannot add them
to foreign nodes in the same write. Existing node labels, owner references and
finalizers are immutable.
First reservation may add only the protected team-node, used-team and used-run
labels. The dedicated taint and all foreign taints stay unchanged. The launcher
may add or remove its reservation taint and add its quarantine taint, both with
`NoSchedule`. Annotations and the cordon remain writable for cleanup, quarantine
and retirement. Other Kubernetes identities retain their existing access.
Only the launcher Pod opts into API token mounting. Its ServiceAccount disables
automount for other Pods that use it without an explicit choice.

Upgrading from an install whose Jobs ran in another namespace: let Jobs and node
reservations recorded under the old namespace drain first, or delete those Jobs
and remove the `sparkwing.dev/node-reservation`, `sparkwing.dev/reservation-namespace`
and `sparkwing.dev/award-binding` annotations and the `sparkwing.dev/cloud-reserved`
taint from their nodes. The launcher logs every node still reserved under
another namespace and never reuses it.

A node whose reservation annotations are malformed, mismatched or refused by
the controller is quarantined: cordoned, tainted `sparkwing.dev/quarantined`
and annotated with the cause. The launcher logs it and keeps claiming for
other nodes once that persists. Inspect the node, then delete it or remove the
taint and annotation. The launcher can update and patch every Node; RBAC cannot narrow that,
because Karpenter names nodes at launch and RBAC has no label or field
restrictions.

Grant Pod and Job creation in the job namespace only to the launcher
ServiceAccount. Kubernetes administrators and the Job controller remain trusted.
Do not bind namespace edit/admin roles to customer accounts. Customer Job and
runner ServiceAccounts receive no such rights. Keep Cloud nodes tainted and keep
other workloads from tolerating those taints. Cluster DaemonSets such as
`aws-node`, `ebs-csi-node` and `kube-proxy` tolerate every taint and run
privileged there; they remain trusted. No RoleBinding can revoke a grant
made by another RoleBinding, so audit existing namespace and cluster bindings.

The chart labels infrastructure Pods `app: sparkwing-controller`,
`app: sparkwing-launcher` and `app: sparkwing-runner`. Customer Pods use
`app: sparkwing-job`. Exclude these values from any baseline allow-all policies
that would union away the corresponding chart fences. The cluster must enforce
NetworkPolicy; Sparkwing does not test enforcement at runtime, so verifying it
is the operator's periodic check.

`values.yaml` lists the supported chart values.

The runner fills Go caches while preparing claimed work. Startup module warming
and `runner.goCache.warmModules` are removed. Rendering fails if
`runner.goCache.warmModules` is set, even to an empty list. Unset it.
Persistent cache volumes remain configured through `runner.goCache.persistence`.
