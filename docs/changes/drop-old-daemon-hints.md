### Removed

- **daemon (Breaking):** `sparkwing daemon stop --force` and the dashboard route no longer explain a version mismatch
  A local controller too old for `daemon stop --force`, and a CLI old enough to
  call the removed dashboard route, now get a plain not-found error.
