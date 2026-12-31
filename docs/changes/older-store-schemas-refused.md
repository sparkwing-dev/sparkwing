### Removed

- **store (Breaking):** Stores older than schema 58 no longer upgrade in place
  The controller refuses one unchanged. Open it once with v0.99.0 first. A
  store whose old OIDC audit rows still hold raw audience and subject text is
  refused too, and needs the same start. See the
  [migration guide](docs/migrations/_unreleased.md#open-older-stores-with-v0990-first).
