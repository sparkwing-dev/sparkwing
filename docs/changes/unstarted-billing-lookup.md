### Fixed

- **controller:** Cancelling a run no longer holds up a local controller with a large database
  Each cancelled run and each cancelled job read every billing record of the
  team while holding the database, so other requests waited behind it.
