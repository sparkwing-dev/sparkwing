### Removed

- **charts (Breaking):** `controller.replicas` is removed from the `sparkwing-full` chart
  The chart always runs one controller replica. A value of `0` used to stop the
  controller; it now runs one pod.
  Values removed in earlier releases, such as `web` and `ingress.allowInsecure`,
  are ignored and no longer fail the render. See the
  [migration guide](docs/migrations/_unreleased.md#delete-removed-chart-values).
