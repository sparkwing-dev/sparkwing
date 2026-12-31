### Fixed

- **cli:** Old version policy files are removed from the engine cache
  Every published policy left a file behind, and each start read them all. The
  newest two stay.
