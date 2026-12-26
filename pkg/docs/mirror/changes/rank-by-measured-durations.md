### Added

- **controller:** `GET /api/v1/runs/{run}/local-host/job-durations`
  A run owner can read recent local timings for jobs in its plan. The
  controller returns timings only on its private local socket.

### Changed

- **admission:** Local runs use measured job durations to rank waiting jobs
  A long build can go ahead of a short check at the same depth. Sparkwing
  averages successful local first attempts without retries across the
  latest 20 finished executions of the same pipeline in the repository.
  Jobs with no measurements use the median duration. With no usable history
  the run keeps ranking by chain length. See
  [order within a run](docs/admission.md#order-within-a-run).
