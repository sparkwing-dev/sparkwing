### Changed

- **api (Breaking):** Failed log, log search and event stream reads answer the documented error envelope
  Clients that send `Accept: application/json` to the log and search routes
  already got it. Other clients got `error` as a string. A log that cannot be
  read answers 500, or 503 when a retry can help, in place of 502. A live log of
  an unknown job answers 404 in place of 501. The dashboard's log search shows
  why a search was refused. See the
  [migration guide](docs/migrations/_unreleased.md#read-the-error-envelope-from-failed-log-and-event-stream-reads).
