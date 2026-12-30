### Changed

- **charts:** `controller.shedQueueDepth: 0` turns off queue shedding even under a limits profile
  If you copied this line from the old defaults and set `controller.limitsProfile`,
  delete it to keep the profile's depth. A 0 in `claimsPerRunnerMinute`,
  `heartbeatsPerRunnerMinute` or `requestsPerMinuteAlarm` now also overrides the
  profile. The chart used to drop these zeros.
