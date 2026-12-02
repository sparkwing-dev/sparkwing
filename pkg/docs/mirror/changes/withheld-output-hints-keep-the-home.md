### Changed

- **cli:** Error hints no longer steer callers to a new Sparkwing home
  When a sibling pipeline refuses discovery with `isolated_home_required`, the
  withheld-output notice now names `sparkwing pipeline show --pipeline <name>
  --show-withheld` instead of retrying under temporary `HOME` and
  `SPARKWING_HOME` directories. Version-skew and build-mismatch refusals
  recommend `sparkwing daemon restart --force`, and an unadmitted run that
  meets a running controller is told to stop it or run without
  `--allow-unadmitted`. A separate home starts a second controller that does
  not share CPU admission with the first, so it is no longer offered as a
  routine remedy.
