### Fixed

- **sdk:** Plan and declaration errors name the job, step or group at fault
  A dependency cycle lists the ids that form it. An unknown pipeline, job or
  step repeats the name that was asked for. A refused concurrency cost gives
  the cost, the group and its capacity.
- **runner:** A failed job says which input or step was wrong
  An oversized SDK message, a broken pipe to the pipeline process, a refused
  service request and a damaged run record each had one fixed message. They now
  name the field, limit, hash or I/O error.
- **cli:** `pipeline new` names the `package.json` it cannot use, and says why npm did not start
  Every npm failure used to read as "npm is not on PATH".
- **controller:** An OIDC signing key that does not parse reports the parser's reason
