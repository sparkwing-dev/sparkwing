### Fixed

- **runner:** Local runs record job CPU and memory samples again
  The run page's Resources view and `sparkwing runs stats --sizing` had no
  data because no runner reported samples. Jobs run by the local controller
  now store one sample every five seconds and one when they finish. A job
  that ends before the daemon measures it stores none. Each sample writes one
  controller audit line, as each claim heartbeat already does. Enrolled,
  Kubernetes and Cloud runners still record no samples. A controller that
  stops answering can delay the end of a job by at most two seconds. CPU used by short
  processes can be undercounted; see
  [resource usage metrics](docs/observability.md#resource-usage-metrics).
