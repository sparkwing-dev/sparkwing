### Fixed

- **controller:** Every run host request is told to retry when storage is full
  A full SQLite disk now answers HTTP 503 with `Retry-After`. Only the run
  snapshot did so before, and other requests answered 500, which ended the run.
