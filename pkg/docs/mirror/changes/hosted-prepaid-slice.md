### Added

- **Cloud billing:** Hosted PostgreSQL controllers can prepay metered jobs in 120- or 180-second slices
  with `SPARKWING_HOSTED_SLICE_SECONDS`. The default remains 60 seconds. Larger slices raise the
  [admission reservation](docs/billing.md#metering) and give funded jobs longer leases.
