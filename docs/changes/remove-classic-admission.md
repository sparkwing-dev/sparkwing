### Changed

- **admission (Breaking):** Machines without an `admission.mode` setting now run `auto`
  They ran `classic`. Workload class, waiting time and run order now decide
  between jobs of equal priority, short measured jobs can use capacity a blocked
  job has reserved, and one short job at a time can start beyond the CPU budget.
  Set `mode: custom` to turn any of these off. See the
  [migration guide](docs/migrations/_unreleased.md#replace-the-classic-admission-mode).

### Fixed

- **admission:** Changing the admission mode no longer crashes the controller at startup when queued work fits under the new order
  The controller restored the queue, found a waiter it now owed a grant, and
  stopped. It now grants that waiter during startup.

### Removed

- **admission (Breaking):** Remove the `classic` admission mode
  A `config.yaml` that still names it is refused with the file, the line and the
  fix. Use `auto`, or delete the line. Queues stored by a controller that ran
  `classic` are kept. See the
  [migration guide](docs/migrations/_unreleased.md#replace-the-classic-admission-mode).
