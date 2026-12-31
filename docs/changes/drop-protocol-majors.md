### Removed

- **wingwire (Breaking):** `ProtocolMajor`, `MinProtocolMajor`, `ProtocolFloor`, `ProtocolFloors` and `ReleasedProtocolFloors` are gone
  A CLI, runner or pipeline binary refuses a local controller only when its
  `BuildIdentity` differs. The refusal names both versions and
  `sparkwing daemon restart --force`. The controller's probe still sends
  `protocol_major: 4`, which v0.99.0 requires, so a v0.99.0 machine upgrades in
  place with `sparkwing update`. It omits `native_protocol_major`. See the
  [migration guide](docs/migrations/_unreleased.md#read-the-daemon-probe-by-build-identity).
