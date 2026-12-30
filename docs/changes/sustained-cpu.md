### Fixed

- **controller:** `runs stats --sizing` and Capacity show measured sustained CPU
  Both showed each run's peak CPU as its sustained CPU. New runs record the level
  that covers 80% of a job's CPU readings, and never less than their mean. A
  pipeline's figure falls once 19 of its last 20 runs are new.
