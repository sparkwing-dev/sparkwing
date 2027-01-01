### Removed

- **controller (Breaking):** `POST /api/v1/runs/{run}/jobs/{job}/reconcile` returns an execution award only in `fence`
  The full `claim` form is gone. The v0.99.0 CLI and runner already ask for
  `fence`, so they keep working with this controller, and this CLI and runner
  keep working with a v0.99.0 controller. A run host from before v0.84.0 does
  not ask for `fence` and must be upgraded. See the
  [migration guide](docs/migrations/_unreleased.md#stop-using-removed-controller-fields).
