### Changed

- **controller, engine:** A waiting run owner holds one snapshot read open at
  the controller instead of polling it every 250 to 500 ms. The owner sends its
  snapshot's weak version as `If-None-Match` with `X-Sparkwing-Snapshot-Wait`.
  The controller reads the run again on a commit to it or its team, a revoked
  credential or ended session, a lease or credential deadline, a placement
  clock, or every second while a ready job may not yet run on its owner. It
  answers once a read shows a change the owner acts on, or with `304 Not
  Modified` after at most 25 s, and it never holds a database connection while
  waiting. Every owner snapshot answer carries the version as a weak `ETag`.
  Released engines keep polling and work unchanged. A new engine against an
  older controller, which ignores the condition, reads at most every 500 ms as
  before.
