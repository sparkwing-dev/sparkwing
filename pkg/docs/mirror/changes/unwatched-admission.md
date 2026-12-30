### Fixed

- **controller:** Cores held for a finished job come back when its release is lost
  If the local controller was down when a job finished, a runner that kept
  running held the job's cores and memory until it exited. The controller now
  takes them back about a minute after the runner stops watching the job. A job
  that still has processes running keeps its capacity until they exit.
