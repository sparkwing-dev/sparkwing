### Fixed

- **controller + runner:** Jobs keep their logs whatever their names are
  A controller that stores logs on a filesystem lost a job's output when the
  job's escaped name was longer than 255 bytes. On macOS and Windows it also
  lost output when two jobs in one run had names that differed only by letter
  case, such as `Build` and `build`. The run waited about a minute and reported
  the log as `writer_lost`. Such names now get a directory named by their
  SHA-256, and crash cleanup finds the processes of jobs with long names.
  Existing logs stay readable. Upgrade every controller that shares a database
  together: an older one cannot read the new directories.
