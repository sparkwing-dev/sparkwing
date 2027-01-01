### Removed

- **cli (Breaking):** `sparkwing dashboard status` no longer checks for a dashboard from v0.67 or earlier
  The oldest version it must work beside is v0.99.0, which never ran a separate
  dashboard process. The `warning` field, which only this check set, is gone from
  its JSON output.
