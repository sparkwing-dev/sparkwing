## Read the daemon probe by build identity

`GET /api/v1/local/controller/probe` on `api.sock` and the Go type
`wingwire.HelloAck` carry only `protocol_major`, `binary_version`,
`build_identity` and `draining`.

`protocol_major` is always 4 and stays only for v0.99.0 clients. Compare
`build_identity` with `wingwire.BuildIdentity` instead. Different values mean
the two builds cannot work together. When no runs are active, run
`sparkwing daemon restart --force` with the installed build.

The removed fields are `HelloAck.native_protocol_major`,
`HelloAck.store_schema_version`, `HelloAck.store_ready`, `HelloAck.store_error`,
`HelloAck.api_ready` and `HelloAck.api_error`. They have no replacement on the
probe. Read `sparkwing daemon status` or `sparkwing doctor`.
