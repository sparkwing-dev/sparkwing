### Fixed

- **scheduler:** A failed lookup of the previous run no longer starts a second one
  A schedule whose overlap policy needs the previous run's state launched anyway
  when that lookup failed. The due time now stays due, and each tick reports the
  failure until the lookup works.
