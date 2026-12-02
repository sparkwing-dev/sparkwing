### Changed

- **controller:** Reduce PostgreSQL round trips during job execution and plan acceptance
  The controller reads database time alongside existing queries and keeps fresh checks at lease fences.
