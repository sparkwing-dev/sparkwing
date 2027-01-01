### Removed

- **cli (Breaking):** `sparkwing dashboard status` no longer checks for a dashboard from v0.67 or earlier
  The command no longer reads `~/.sparkwing/dashboard.pid`. The `warning` field,
  which only this check set, is gone from its JSON output.
