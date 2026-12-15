### Fixed

- **admission:** Favor the earlier run when ready jobs tie under adaptive scheduling
  Jobs from several runs previously competed only by the time each job became
  ready. Under class aging, equal-priority, equal-score jobs now prefer the
  run that first requested capacity on this machine when both fit. An older waiting job still gains class score as
  more work arrives.
