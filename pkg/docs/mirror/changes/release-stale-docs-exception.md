### Added

- **release:** Allow an explicit stale-docs exception for an emergency cut
  Pass `--allow-stale-docs cut:documented:published` with all three versions.
  The published index signature must verify, and the exception applies only
  when the requested cut and both observed versions match.
