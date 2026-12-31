### Fixed

- **sparks:** A copied library whose path ends in a major version keeps its own name
  `pipeline sparks inflate` copied `example.com/a/v2` and `example.com/b/v2` to
  the same `sparks/v2` directory, so the second was refused. A copy is now named
  after the library and its major version, as in `sparks/a-v2`.
