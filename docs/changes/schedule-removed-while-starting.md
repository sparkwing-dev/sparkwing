### Fixed

- **schedules:** Starting a schedule that is removed at the same moment is refused instead of failing
  Run now answered a server error when the schedule was removed while its run
  was being admitted, and a due run in the same situation reported a database
  error. Both now answer that the schedule was not found, and no run starts.
