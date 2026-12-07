### Added

- **Cloud billing:** Hosted PostgreSQL controllers can prepay eligible jobs in 120- or 180-second slices
  Set `SPARKWING_HOSTED_SLICE_SECONDS` at startup. Overflow jobs and jobs with
  insufficient funds for the preferred slice use the [60-second slice](docs/billing.md#metering).
