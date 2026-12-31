### Removed

- **daemon (Breaking):** The local controller's probe omits store schema, store readiness and API readiness
  No command read `store_schema_version`, `store_ready`, `store_error`,
  `api_ready` or `api_error`. `sparkwing daemon status` and `sparkwing doctor`
  report the controller's state. See the
  [migration guide](docs/migrations/_unreleased.md#read-the-daemon-probe-by-build-identity).
