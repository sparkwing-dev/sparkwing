### Fixed

- **controller:** `--limits-profile` help lists the shed queue depth and names flags as the only override
  The help said a profile yields to the environment, and no environment
  setting feeds these guards. It left out the shed queue depth, which a
  profile also sets.
