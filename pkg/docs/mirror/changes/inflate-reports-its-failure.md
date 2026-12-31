### Fixed

- **sparks:** `pipeline sparks inflate` and `pipeline sparks catalog` report a failed `go mod download`
  When go failed after printing part of its answer, the failure showed as a JSON decode
  error. When it failed after printing a whole answer with no error in it, the failure
  passed as success. Copy failures in `inflate` now name the module.
