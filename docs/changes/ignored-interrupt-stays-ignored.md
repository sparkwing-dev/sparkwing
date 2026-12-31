### Fixed

- **cli:** A command started with the interrupt or hangup ignored keeps running
  Under `nohup`, or as a script's background command, `pipeline new`,
  `pipeline sparks inflate` and a pipeline compile stopped their tool on the
  ignored signal, printed `context canceled` and exited 1. They now keep running,
  as do `debug resume` and a `pipeline trigger` that does not host the run on
  this machine.
