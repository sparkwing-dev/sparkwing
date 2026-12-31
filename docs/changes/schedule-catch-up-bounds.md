### Changed

- **cli + controller (Breaking):** A schedule write refuses a catch-up window outside 2m to 24h, except an override of `0s`
  `sparkwing schedules set --catch-up 48h` was accepted and is now refused. So
  is an override under 2m, and a repository declaration over 24h sent to the
  controller. The error names the value and both bounds. Use a window from 2m
  to 24h.
- **cli + controller (Breaking):** A catch-up override of `0s` turns catch-up off
  It ran with the 1h default. A fire more than two minutes late is now recorded
  as missed. This includes a `0s` override stored before the upgrade. To keep
  the 1h window, set `--catch-up 1h` on the schedule.

### Fixed

- **controller:** A schedule whose stored catch-up override is under 2m starts firing
  Every tick refused such a schedule, so it never fired. After upgrade it fires
  with a 2m window.
