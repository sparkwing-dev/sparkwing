### Added

- **Cloud billing:** Hosted PostgreSQL controllers can prepay metered jobs in 120- or 180-second slices
  with `SPARKWING_HOSTED_SLICE_SECONDS`. The [default 60-second slice](docs/billing.md#metering)
  also applies when the balance or overflow allowance cannot cover the preferred slice.
