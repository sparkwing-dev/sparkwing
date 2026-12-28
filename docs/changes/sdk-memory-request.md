### Added

- **sdk:** The Go SDK can declare the memory a job reserves with `JobNode.MemoryGB` and `JobGroup.MemoryGB`
  The request is sent as `memory_bytes`. A host that does not support it refuses
  the plan and names the field.
