### Fixed

- **admission:** A memory reservation stays held until its job uses the memory
  The admission daemon took the whole reservation off the memory other programs
  use, which offered the unused part to the next job. It now takes off only what
  the job has used. A request that names only memory also keeps the one-core
  default instead of reserving no CPU. A request for more memory than other
  programs leave free is no longer overtaken forever by jobs that ask for none. On
  macOS, a job that runs many short commands no longer reads as unmeasured.
