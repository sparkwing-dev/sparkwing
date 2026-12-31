## Stop using removed controller fields

`POST /api/v1/runs/{run}/jobs/{job}/reconcile` returns an execution award only
in `fence`. The `claim` field and the `X-Sparkwing-Reconcile-Award` response
header are gone, and the controller ignores
`X-Sparkwing-Reconcile-Award-Format`. Read the capability, binding and lease
expiry from `fence`.

A concurrency slot response no longer carries `SupersededIDs`,
`PreviousCapacity`, `DriftNote`, `Position`, `QueueLength` or `Holders`. They
have no replacement in this response.

These API schema entries are gone:

- `components.schemas.internal.controllerwire.ReconcileResponse.properties.claim`
- `components.schemas.internal.runstate.AcquireSlotResponse.properties.SupersededIDs`
- `components.schemas.internal.runstate.AcquireSlotResponse.properties.PreviousCapacity`
- `components.schemas.internal.runstate.AcquireSlotResponse.properties.DriftNote`
- `components.schemas.internal.runstate.AcquireSlotResponse.properties.Position`
- `components.schemas.internal.runstate.AcquireSlotResponse.properties.QueueLength`
- `components.schemas.internal.runstate.AcquireSlotResponse.properties.Holders`
- `components.schemas.internal.runstate.ConcurrencyHolder`
