### Fixed

- **admission:** A memory reservation stays held until its job uses the memory
  The admission daemon took the whole reservation off the memory other programs
  use, which offered the unused part to the next job. It now takes off only what
  the job has used. A request that names only memory also keeps the one-core
  default instead of reserving no CPU. Pipelines cannot reserve memory yet, so
  their scheduling does not change.
