### Fixed

- **runner:** Retry the same plan submission while its owner lease is live when
  the controller connection is interrupted. Cancellation, authority refusals,
  and the local controller call deadline stop the retry.
