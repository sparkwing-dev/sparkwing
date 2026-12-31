### Fixed

- **runner:** A failed dependency cache leaves its cause in the host log
  The cause can name paths on the host, so it goes to the runner's log, masked.
- **runner:** A failure after a job settled is logged
  An admission that could not be released, or cleanup that failed, left no trace
  once the job had its result.
- **controller:** The local controller log says why work was skipped or is waiting
  It now covers a stop that waits because the runner process cannot be
  inspected, a refused connection on its older socket, a budget that was not
  applied to a run, idle exit that is off or postponed, and a queue without
  start estimates.
