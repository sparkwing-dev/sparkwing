### Fixed

- **cli:** Engine and version policy downloads end when the connection stalls
  `sparkwing pipeline upgrade` could wait forever on an origin that accepted the
  connection and never answered. Each request now fails after 30 seconds without
  response headers, or 30 minutes in total. A timed-out GitHub release download
  then tries GitHub's API, whose requests have the same limits. The signed
  version policy gets 10 seconds, then the cached policy is used.
