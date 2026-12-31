### Removed

- **api (Breaking):** A run receipt no longer carries `cost`
  The controller had no rate to compute it from, so it always answered zero
  cents, and `sparkwing runs status --view receipt` printed that and `settled
  false`. `receipt_sha` changes with it. See the
  [migration guide](docs/migrations/_unreleased.md#stop-reading-cost-from-run-receipts).
