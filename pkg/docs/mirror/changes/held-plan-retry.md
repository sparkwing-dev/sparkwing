### Fixed

- **runner:** Retry the same plan submission while its owner lease is live when
  the controller connection is interrupted. Cancellation and authority refusals
  stop the retry.
