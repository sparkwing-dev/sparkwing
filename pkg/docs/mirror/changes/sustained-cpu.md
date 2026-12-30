### Fixed

- **controller:** Sustained CPU in `runs stats --sizing` and Capacity is measured
  Both showed each run's peak CPU as its sustained CPU. New runs record the level
  that covers 80% of a job's CPU readings, and never less than their mean. Older
  runs keep the peak until newer ones replace them.
