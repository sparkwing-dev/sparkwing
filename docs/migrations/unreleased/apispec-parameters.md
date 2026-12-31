## Stop sending three ignored query parameters

The OpenAPI spec no longer declares three query parameters that the controller
ignores:

- `run` on `GET /api/v1/pipelines/{name}/latest`. The controller takes the run
  from the credential.
- `pending` on `GET /api/v1/approvals`. The route lists only pending approvals.
- `job` in the query of `GET /api/v1/runs/{run}/jobs/{job}/logs`. The path names
  the job.

A request that still sends one of them gets the same response as before. If you
generate a client from the spec, regenerate it and delete these arguments from
your calls.
