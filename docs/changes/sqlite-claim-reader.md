### Fixed

- **controller:** A local controller admits jobs and renews leases while it searches for work
  The search delayed lease renewals, and a run on a loaded controller could
  lose its owner.
