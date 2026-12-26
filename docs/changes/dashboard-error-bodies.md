### Fixed

- **web:** Dashboard server errors no longer repeat the underlying cause
  A 5xx answer from a dashboard read carried the internal error text, which could
  quote stored values. The cause now goes only to the masked request diagnostic.
  A whole-run log read marks a job whose log failed without quoting the cause.
