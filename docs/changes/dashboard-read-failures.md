### Fixed

- **web:** The dashboard shows a failed read instead of an empty view
  Runs, run logs, log search, retry attempts, approvals, debug pauses,
  pipelines, schedules, trends, Queue, Capacity and Fleet reported a controller
  error as no data, as a wrong reason or as still loading. Each now shows the
  error. When the account or team lookup fails, the page says so and tries again
  until the controller answers. A log completeness check that fails is tried
  again, and a refused request shows the controller's message instead of its JSON.
