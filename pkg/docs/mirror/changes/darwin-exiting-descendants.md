### Fixed

- **orchestrator:** On macOS, job cleanup waits for killed descendants to release their files
  This applies when a job is cancelled or finishes. Cleanup reported a descendant as gone when its exit began, so later work could still
  find its locks held. If a descendant has not finished exiting when cleanup reaches its time limit,
  cleanup reports it. If Sparkwing cannot tell which session an exiting process belongs to, it waits
  100 ms, logs a warning and continues.
