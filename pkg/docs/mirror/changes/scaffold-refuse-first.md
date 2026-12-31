### Fixed

- **cli:** A refused `sparkwing pipeline new` leaves the project as it was
  The command wrote new files before it refused a misspelled `--on` value, an
  invalid `sparkwing.yaml` or `package.json`, or a job file that already exists.
  A Go project without a `sparkwing.yaml` now gets a new one.
