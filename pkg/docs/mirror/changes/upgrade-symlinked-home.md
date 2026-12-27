### Fixed

- **cli:** `sparkwing pipeline upgrade` works when the Sparkwing home is reached through a symlink.
  The upgrade refused the staged SDK install as an invalid SDK command. With the home inside the
  checkout, staging copied itself until the file name was too long. Paths to cached engines under
  such a home are now shown with the symlink resolved.
