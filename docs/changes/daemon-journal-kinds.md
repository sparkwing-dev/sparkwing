### Fixed

- **cli:** `sparkwing daemon events --explain` prints `Daemon began draining` for a `drain_begin` record
  The sentence ended in `for` with no version. The admission diagnosis page
  names the `rejection` kind, which it called `rejected`. A record written by
  v0.64 to v0.69 with a kind later releases do not write, such as
  `connection_opened` or `cancel`, prints as the kind followed by its data, and
  `--explain --run` does not follow the run links in it.
