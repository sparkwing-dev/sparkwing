### Fixed

- **dashboard:** A job group shows the true state of its jobs
  A group whose jobs were cancelled, skipped or waiting for approval showed as a
  success. It now shows its most urgent state: failed, then waiting for
  approval, running, waiting, cancelled, success and skipped. Waiting jobs,
  approvals and reused jobs also have their own dot colors.
