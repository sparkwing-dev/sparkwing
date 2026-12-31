### Fixed

- **dashboard:** The Pipelines view applies filters to every pipeline
  The view listed a pipeline with no run among the 200 loaded under every filter
  and marked it `never run`. It now matches that pipeline by its latest run, and
  the row shows when that run was.
