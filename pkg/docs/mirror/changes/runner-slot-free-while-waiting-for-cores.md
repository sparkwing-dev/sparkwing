### Fixed

- **runner:** Free a run's runner slot while all its jobs wait for cores
  A run kept its runner slot while every one of its jobs was queued for
  machine admission, so on a busy machine runs that could not start held the
  slots runnable runs were waiting for. A run now gives up its slot while all
  its jobs wait for cores and takes it back when one is admitted; admitted
  work never waits for a slot.
