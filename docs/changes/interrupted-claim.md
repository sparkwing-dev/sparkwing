### Fixed

- **controller:** Tell waiting runners to retry when shutdown interrupts an idle claim
  The controller could report an empty queue when shutdown interrupted the wait.
  A claim that reaches its normal wait limit still succeeds with no work.
