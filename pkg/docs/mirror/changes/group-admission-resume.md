### Fixed

- **runner:** Jobs sharing a concurrency group can proceed when another run takes a waiting job's runner slot
  Returning an unstarted job preserves its queue deadline. Once the store
  records cancellation or a terminal outcome for the job, its owner can stop
  waiting for a runner slot and settle the run. Siblings can suspend while
  the owner waits for inventory.
