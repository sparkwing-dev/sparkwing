### Fixed

- **controller + runner:** Jobs keep their logs whatever their names are
  A controller that stores logs on a filesystem lost a job's output when the
  job's escaped name was longer than 255 bytes. On macOS and Windows it also
  lost output when two jobs in one run had names that differed only by letter
  case, such as `Build` and `build`. A job whose name contained a control
  character from U+0080 to U+009F lost its output on any storage. The run waited
  about a minute and reported the log as `writer_lost`. These jobs now keep their
  logs, and crash cleanup finds the processes of jobs with long names.
  Existing logs stay readable. Upgrade every controller that shares a database
  together. An older controller can neither read nor finish a log that a newer
  one started, for any job whose name gets a new directory.
