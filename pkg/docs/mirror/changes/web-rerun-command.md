### Fixed

- **web:** A run's Setup tab shows its rerun command and environment variable names
  Both rows were missing. The command quotes each argument for a POSIX shell and
  leaves out secret arguments, so add those before you rerun.
