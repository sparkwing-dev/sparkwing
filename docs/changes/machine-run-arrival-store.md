### Changed

- **Storage (Breaking):** Record the first machine capacity request for each run
  The schema baseline advances to version 58. The controller stores the run's
  arrival alongside its first admission ticket so later jobs retain their place
  after the ticket expires or the controller restarts. See the
  [store upgrade guide](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-58).
