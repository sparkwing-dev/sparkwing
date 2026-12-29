### Added

- **admission:** `admission.min_cpu_share` keeps a share of the machine's CPU on offer while other programs are busy
  Set a percentage such as `25%` so queued jobs keep starting when other
  programs use most of the CPU. It is off by default, never affects memory and
  does not guarantee physical CPU. The 20% reserve and `admission.budget` still
  cap what admission offers. `sparkwing queue list` and wait reasons show when
  the share applies. Restart the daemon after a change. See
  [Minimum CPU share](docs/machine-config.md#minimum-cpu-share).
