### Fixed

- **admission:** Grant queued local work when machine capacity grows instead of crashing the daemon
  A larger container CPU quota, or a daemon restart with a larger
  `admission.budget`, crashed the local daemon when a queued job then fit. The
  daemon now grants that job once. On restart it first cancels requests whose
  process exited or whose run it confirms has ended, so the added capacity goes
  to live work.
