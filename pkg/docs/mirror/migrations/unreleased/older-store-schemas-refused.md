## Open older stores with v0.99.0 first

The in-place upgrade steps for store schemas 30 to 57 are gone. A store that
the v0.99.0 controller has served opens as before.

If the controller reports `store schema version N is older than this binary` for
a version below 58, or that the store holds OIDC audit rows with raw audience and
subject text:

1. Stop the controller. The refusal left the store unchanged.
2. Start v0.99.0 on that store once and wait until it serves. It copies a SQLite
   store to `<store>.schema-<N>-<time>.bak`, then upgrades it. Give it the usual
   secrets key: it also removes raw OIDC identities from old audit rows, and this
   release no longer does. It upgrades schema 30 and later.
3. Stop v0.99.0 and start this release.
