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

| Type | JSON fields |
| --- | --- |
| `AdmissionRequest` | `semaphores`, `semaphores_only` |
| `Grant` | `semaphores` |
| `Queued` | `key` |
| `Evicted` | `superseded_by` |
| `Holder` | `parent`, `parent_participant_id`, `connection_only`, `admission_waiting`, `active_waiter_participant_ids` |
| `Waiter` | `semaphores` |
| `EventsWindow` | `evictions`, `queue_timeouts` |

In queue output and the API, these paths are gone:

- `QueueState.holders.parent`, `QueueState.holders.parent_participant_id`,
  `QueueState.holders.connection_only`, `QueueState.holders.admission_waiting`
  and `QueueState.holders.active_waiter_participant_ids`, from
  `components.schemas.pkg.wingwire.Holder`
- `QueueState.waiters.semaphores`, from
  `components.schemas.pkg.wingwire.Waiter`
- `QueueState.events.evictions` and `QueueState.events.queue_timeouts`, from
  `components.schemas.pkg.wingwire.EventsWindow`
- the schema `components.schemas.pkg.wingwire.EvictionCount`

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

Also upgrade any enrolled `sparkwing-runner` on the same machine that sets
`runner.local_admission: true`. The new daemon refuses an older one until then.

**Downgrading:** the previous release cannot read a lease saved by this one and
does not start. Let running work finish before you downgrade. If you already
downgraded and the daemon does not start, install this release again, let the
work finish, then downgrade.
