## Request only host capacity from machine admission

The local admission daemon no longer arbitrates semaphores or shared leases.
Pipelines need no change: concurrency groups are held by the controller and
work as before. This affects programs that import `pkg/wingwire`, call the
daemon's admission endpoint, or parse `sparkwing queue list`.

Before:

```json
{"run_id": "deploy", "resources": {"cores": 1},
 "semaphores": [{"name": "prod", "capacity": 1, "cost": 1, "policy": "queue"}]}
```

After:

```json
{"run_id": "deploy", "resources": {"cores": 1}}
```

To run one deploy at a time, put the job in a
[concurrency group](../sdk.md) instead.

**Why:** the daemon had a second concurrency engine that nothing used. The
controller's groups already cover jobs across machines.

**Removed from `pkg/wingwire`:** `SemaphoreClaim`, `EvictionCount`,
`PolicyQueue`, `PolicySkip`, `PolicyCancelOthers`, `NodeSemaphoreParticipant`,
`PlanSemaphoresParticipant`, and these fields:

| Type | Fields |
| --- | --- |
| `AdmissionRequest` | `Semaphores`, `SemaphoresOnly` |
| `Grant` | `Semaphores` |
| `Queued` | `Key` |
| `Evicted` | `SupersededBy` |
| `Holder` | `Parent`, `ParentParticipantID`, `ConnectionOnly`, `AdmissionWaiting`, `ActiveWaiterParticipantIDs` |
| `Waiter` | `Semaphores` |
| `EventsWindow` | `Evictions`, `QueueTimeouts` |

`Holder.Semaphores`, `Waiter.WaitingOn` and semaphore rows in `resources`
remain. The controller fills them from its concurrency groups.

**Queue output:** the summary line reads `N holding, N queued`. Plain output has
no `connected` records, and `holder` records no longer have the parent column
that followed the stalled column. Later columns move left by one.

**Upgrading:** restart a running local daemon with
`sparkwing daemon restart --force`. Leases and queued requests are kept. If your
own program queued a request with a semaphore, that request is refused with a
reason that names `semaphores`; send it again without the field. A request that
held a semaphore keeps its cores and memory.

**Downgrading:** the previous release cannot read a lease saved by this one and
does not start. Let running work finish before you downgrade.
