### Fixed

- **controller:** A `tz: local` schedule fires when a minimum cron interval is set
  With `min_cron_interval_seconds` set, each tick refused the schedule with
  `unknown time zone local`. The interval check reads `local` as the zone of
  the controller's host, as the rest of the scheduler does.
