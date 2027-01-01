### Removed

- **api (Breaking):** The object store breaker has no `reset` field
  `ObjectStoreBreaker.reset` always said `day`, and
  `sparkwing operator object-store status` and `reset-breaker` no longer print
  it. See the
  [migration guide](docs/migrations/_unreleased.md#stop-reading-the-reset-field-of-the-object-store-state).
