### Changed

- **controller + runner:** Omit held accepted spec and plan from node startup snapshots
  Direct node claim and claim-exchange responses seed the acceptance generation in
  `X-Sparkwing-Accepted-Generation`, job hosts send the sealed identity they already
  hold via `X-Sparkwing-Accepted-Held`, and the controller omits `Run.Spec` and `Run.Plan`
  from `GET /api/v1/runs/{run}/local-host/nodes/{job}/snapshot` when the stored verified
  run matches. Job startup also drops two redundant snapshot reads before the first
  command, cutting per-job snapshot bytes across 25 sampled jobs from a 1,000-job plan
  from 5.04 MB across 6 reads to 35.7 KB across 4 reads. Pass
  `--node-snapshot-omission=false` to `sparkwing-controller` to disable omission and
  always send full snapshot documents.
  See the [controller API reference](docs/api-reference.md).
