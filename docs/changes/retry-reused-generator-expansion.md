### Fixed

- **controller:** Retry failed generated jobs when the source job was reused
  A failed-only retry could end with `owner execution lost` before any
  generated job ran. The controller now accepts generation zero when a
  successful source job supplied a reused result without a new claim.
