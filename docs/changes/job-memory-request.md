### Added

- **pipelines:** A job can reserve memory with Go `MemoryGB(n)` or TypeScript `memoryGB(n)`
  Local admission starts the job when that much memory is free, or once no other
  job is running if the machine cannot free that much. Jobs that do not ask
  reserve none, as before. The request is not a limit. See
  [Memory requests](docs/admission.md#memory-requests).
