### Fixed

- **controller:** Page run summaries in index order
  The summary list skips plan bodies and searches only jobs with attention
  reasons or accepted expansions. An unreadable sealed plan body by itself
  no longer marks the run's arguments "(unavailable)" in the list.
