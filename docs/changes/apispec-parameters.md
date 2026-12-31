### Removed

- **api (Breaking):** The OpenAPI spec omits three query parameters that the controller ignores
  The spec listed `run` on `GET /api/v1/pipelines/{name}/latest`, `pending` on
  `GET /api/v1/approvals` and a `job` query parameter on
  `GET /api/v1/runs/{run}/jobs/{job}/logs`. None of them changed a response. The
  controller refuses no request that it accepted before: it still ignores all
  three. A client generated from the spec loses the three arguments. See the
  [migration guide](docs/migrations/_unreleased.md#stop-sending-three-ignored-query-parameters).

### Fixed

- **api:** The OpenAPI spec declares `run` on `GET /api/v1/secrets/{name}` and `q` on `GET /api/v1/operator/teams`
  The controller reads both, and the spec left them out.
- **api:** The OpenAPI spec marks `limit` as optional on `GET /api/v1/runs` and `GET /api/v1/runs/grep`
  The spec marked it as required. The controller uses 50 when a request omits it.
