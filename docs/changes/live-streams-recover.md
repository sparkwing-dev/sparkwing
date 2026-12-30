### Fixed

- **dashboard:** A live job log resumes after its connection drops
  The log stopped updating and said nothing until the job ended. It now says
  that it was interrupted, reconnects and continues from the last line it
  showed.
- **dashboard:** The event stream of a finished dry run ends
  The controller kept the stream open and read the run's events four times a
  second for as long as the page stayed open.
