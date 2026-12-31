### Removed

- **controller (Breaking):** `sparkwing_node_seconds_total` has no `local` series
  Nothing counted the seconds it promised, so it always read zero. The `cloud`
  series, which comes from the credit ledger, is unchanged.
