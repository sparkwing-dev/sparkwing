### Fixed

- **controller:** `sparkwing runs list` reads only the runs its filters select
  A filtered list decoded every run in the team's history until the page filled, so `--status running` or a
  pipeline with no runs decoded all history and could pass two minutes. The controller
  now tests the pipeline, status, branch, SHA prefix, repository, parent and time filters in the store query and
  decodes only the runs they select; the status, SHA, parent and time filters read the schema 46 index
  `idx_runs_list_filter`. `--error` and `--search` still match in the controller.
