### Changed

- **Local runs:** The local controller deletes the source checkouts of a run
  once the run has been finished for an hour, whether it passed or failed. Until now they
  stayed until the run's history was deleted, which by default was never, and
  could fill the disk. Checkouts left by earlier versions are deleted too.
  Logs, artifacts and history stay. Files a job left in its checkout are
  deleted with it, so copy anything you need from a failed run within the hour.
