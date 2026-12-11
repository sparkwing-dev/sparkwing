### Fixed

- **Discard stale process rows on macOS.** A session scan omits a process when the kernel reports it exited between the process snapshot and session lookup.
