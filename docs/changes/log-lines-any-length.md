### Fixed

- **logs:** Searches read lines of any length
  Searching a run's logs, or logs across runs, stopped at the first line over
  1 MiB. Numbered grep (`grep` with `line_numbers=1`) stopped at the first line
  over 4 MiB without saying so. All three now read the whole log.
- **logs:** A log over 64 MiB keeps all output up to the cap and ends with the truncation line
  A job that wrote more than 64 MiB could lose up to the last 1 MiB before the
  cap and the line saying the log was truncated, and its log was reported as a
  failed upload. The truncation line now fits inside the cap.
