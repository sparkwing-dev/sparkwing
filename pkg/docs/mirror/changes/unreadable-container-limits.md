### Fixed

- **admission:** A container limit that cannot be read no longer counts as no limit
  A permission or I/O error raised capacity to the whole host. The daemon now
  refuses to start and names the file it could not read. If a limit becomes
  unreadable later, the daemon keeps its last capacity and logs the cause once.
- **runner:** The local runner no longer starts without the budget's OS limits when they cannot be read
  With an `enforce` budget, the runner started with no CPU or memory cap when the
  budget or the machine's size could not be read, and with a cap worked out from
  the whole machine when a container limit could not be read. The runner now waits,
  the log and `sparkwing daemon status` give the cause, and the controller tries
  again.
