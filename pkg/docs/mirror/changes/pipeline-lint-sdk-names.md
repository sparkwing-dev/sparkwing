### Fixed

- **cli:** `pipeline lint` rules match the Go SDK and the memo store
  `plan-runtime-branch` looked for `IsLocal`, a name the SDK had removed, so it
  missed `sparkwing.Runner(ctx)` and flagged `filepath.IsLocal`. It flags the
  first and accepts the second. The `dynamic-group-inert` rule is removed with
  the `JobFanOutDynamic` constructor it checked. The `group-cache-shared` rule
  is removed because it said group members share a memo; each job's memo is its
  own. `guard-misuse` findings name the `when` and `unless` keys of
  `sparkwing.yaml` instead of `require` and `reject`.
