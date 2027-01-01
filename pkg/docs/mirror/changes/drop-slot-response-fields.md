### Removed

- **controller (Breaking):** An acquired concurrency slot no longer reports queue and capacity details
  `AcquireSlotResponse` omits `SupersededIDs`, `PreviousCapacity`, `DriftNote`,
  `Position`, `QueueLength` and `Holders`. No runner or command read them. See the
  [migration guide](docs/migrations/_unreleased.md#stop-using-removed-controller-fields).
