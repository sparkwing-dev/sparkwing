### Fixed

- **api:** An answer the controller cannot encode is a 500, not an empty 200
  The answer has the documented error body, code `internal`. The cause is in the
  controller log.
