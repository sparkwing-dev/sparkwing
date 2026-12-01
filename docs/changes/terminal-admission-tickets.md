### Fixed

- **local admission:** Reclaim CPU tickets from terminal runs
  A run that lost its owner could keep its queued tickets and CPU grants
  while the runner stayed alive. The controller now reconciles those tickets
  during normal operation and at startup. Process-backed grants remain
  charged until their execution sessions are empty.
