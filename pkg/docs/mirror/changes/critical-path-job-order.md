### Added

- **cli:** `sparkwing queue list -o json` reports `rank` and `rank_yielded`
  for ranked waiters. These fields show a job's rank within its run and how
  many times it gave up its place.

### Changed

- **admission:** Jobs waiting within a run now favor longer dependency chains
  A compile step that unlocks tests can go ahead of independent checks
  waiting for the same worker, claim or machine capacity. Other runs keep
  their queue positions. A change in job size can still affect their start
  times. See [order within a run](docs/admission.md#order-within-a-run).
  The admission request changed. Once runs finish, restart an older local
  daemon with `sparkwing daemon restart --force` using the new build.
