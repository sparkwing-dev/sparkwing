### Fixed

- **cli:** `sparkwing daemon events` shows queue priority changes
  An applied `sparkwing queue priority` request writes a `reprioritize` record
  with the priority the run received. The queue header counts the request as
  reprioritized.
