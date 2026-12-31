### Fixed

- **cli:** `sparkwing pipeline sparks lint` reports what it cannot read
  Lint refuses text after the JSON object and a `go.mod` it cannot read; it
  accepted both before. It names a path that is a file instead of calling it missing.
