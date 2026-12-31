### Fixed

- **dashboard:** The Pipelines view and an open run wait for a slow answer before their timers ask again
  Their timers, and the one in a run's paused-jobs panel, asked again while an
  earlier read was still pending. In the Pipelines view and the paused-jobs panel,
  an older answer could then replace a newer one.
  The paused-jobs panel, the approvals count and the Analytics charts stop
  refreshing while their tab is hidden, and catch up at their next interval after
  you return: within 2, 10 and 30 seconds.
