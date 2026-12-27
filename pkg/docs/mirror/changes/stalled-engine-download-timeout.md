### Changed

- **cli:** `sparkwing update` gives a release download 30 minutes instead of 60 seconds
  A link too slow to fetch the executable within a minute could not update. Each
  request now has the limits engine downloads use: 30 seconds for response
  headers, which was 60, and 30 minutes in total. A download that stalls part way
  through therefore takes up to 30 minutes to fail.

### Fixed

- **cli:** Engine and version policy downloads end when the connection stalls
  `sparkwing pipeline upgrade` could wait forever on an origin that accepted the
  connection and never answered. Each request now fails after 30 seconds without
  response headers, or 30 minutes in total. A timed-out GitHub release download
  then tries GitHub's API, whose requests have the same limits. The signed
  version policy gets 10 seconds, then the cached policy is used.
