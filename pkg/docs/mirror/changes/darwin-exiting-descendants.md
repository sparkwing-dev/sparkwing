### Fixed

- **orchestrator:** On macOS, cancelling or finishing a job waits for killed descendants to release
  their files. Cleanup reported a descendant as gone when its exit began, so later work could still
  find its locks held. A descendant in the session's own process group is waited for up to the
  cleanup's limit and reported if it outlasts it. One in another process group that takes longer than
  100 ms to finish exiting is still treated as gone, with a warning in the log.
