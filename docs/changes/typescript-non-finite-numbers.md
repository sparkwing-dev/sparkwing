### Fixed

- **typescript:** A plan setting of `NaN` or `Infinity` fails the plan instead of being dropped
  JSON turned such a number into `null`, so a job with `cores(NaN)` or
  `timeout(Infinity)` ran as if the setting were absent. The error names the
  setting.
