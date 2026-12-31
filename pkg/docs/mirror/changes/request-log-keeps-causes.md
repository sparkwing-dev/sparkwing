### Fixed

- **controller:** The request log records causes that were dropped
  It now covers an event or log stream that stops on a read error, a job log
  that a cross-run search cannot read, a source credential that does not
  decrypt, and a failed local job history query.
