### Removed

- **daemon (Breaking):** The local controller no longer converts queued work saved by a release before v0.99.0
  A home last used by v0.99.0 opens as before, with its queue in order. For an
  older home, install v0.99.0 and run `sparkwing daemon start` once before you
  install this release. Without that step the controller can refuse to start,
  because a queued run has no saved rank or because a queued job waited only for
  a semaphore. See the
  [migration guide](docs/migrations/_unreleased.md#open-a-home-from-before-v0990-with-v0990-first).
