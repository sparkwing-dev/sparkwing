### Fixed

- **doctor:** Session cleanup reports the records it could not read or remove
  A session record that could not be read, or was damaged, was skipped, so `doctor`
  reported success while that session could still run. A record that could not be
  removed was reported as cleaned up. Both are now failures that name the file and say
  what to do, and the other sessions are still cleaned up. A record with a damaged
  process identity now names its process. A forced stop of the local runner fails for
  the same records.
