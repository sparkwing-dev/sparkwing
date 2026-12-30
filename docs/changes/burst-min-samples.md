### Fixed

- **admission:** `interactive_burst.min_samples` below 3 takes effect
  The controller withheld a job's history until it had three samples, so 1 and 2
  behaved like 3.
