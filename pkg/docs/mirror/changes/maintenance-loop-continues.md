### Fixed

- **controller:** One run that cannot be recovered no longer stops the local controller
  A failed recovery step stopped the controller every time it ran, including at
  startup, so the controller could not start again. It now logs the failure at
  most once a minute, recovers the other runs and retries every second. On both
  local and hosted controllers, a run that fails to reconcile no longer holds
  back the runs after it.
