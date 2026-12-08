### Fixed

- **cache:** Verify ordinary local job memo hits before reserving CPU or memory
  This includes static and callback keys for jobs run by the local host or
  already awarded to a runner that shares local admission. Verified hits skip
  the machine queue. Burst jobs still try machine admission first, and a
  saturated runner still waits for capacity before claiming new jobs.
