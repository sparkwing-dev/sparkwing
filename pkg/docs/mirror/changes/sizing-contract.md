### Changed

- **api (Breaking):** `GET /api/v1/sizing` serves the paged `sizing` list its contract declares
  The route answered with a separate `profiles` document that only the dashboard
  read. The CLI and the dashboard now share one type, and `/api/v1/sizing/explain`
  and `/api/v1/pipelines/{name}/sizing` are documented. See
  the
  [migration guide](docs/migrations/_unreleased.md#read-sizing-instead-of-profiles-from-get-apiv1sizing).

### Fixed

- **cli:** `sparkwing runs stats --sizing` reports learned sizing instead of failing
  Every release since v0.68.0 ended it with `controller response is missing sizing`.
  An unmeasured pipeline prints `-`, so a zero is a measured zero.
- **api:** A controller that keeps no sizing refuses with `capability_unsupported`
  It answered HTTP 501 with a body the CLI could not read.
