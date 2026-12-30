### Removed

- **wingwire (Breaking):** `AdmissionRequest` drops `semaphores` and `semaphores_only`, and machine admission no longer shares leases
  The local daemon now arbitrates only host cores and memory. No Sparkwing
  command, runner or SDK requested a semaphore from it: concurrency groups
  belong to the controller, and `.Concurrency(group)`, its capacity and its
  `OnLimit` policies are unchanged. A request that names `semaphores` or
  `semaphores_only` is refused with the field name. `pkg/wingwire` drops the
  matching types and fields, and `sparkwing queue list` drops its Connected
  section, eviction counts and the plain `connected` record and parent column.
  Restart an older local daemon after upgrading. See the
  [migration guide](docs/migrations/_unreleased.md#request-only-host-capacity-from-machine-admission).
