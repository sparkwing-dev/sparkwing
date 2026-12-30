### Fixed

- **cli:** `sparkwing pipeline sparks list -o plain` reports failed lookups
  It printed the declared version as if it had resolved. It now prints the
  libraries that resolved, names the others on stderr and exits non-zero.
