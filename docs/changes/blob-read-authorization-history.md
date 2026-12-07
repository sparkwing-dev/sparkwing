### Fixed

- **controller:** Speed up blob authorization on controllers with large repository histories.
  Upload reservations and record writes batch their checks when many jobs share the same digest.
