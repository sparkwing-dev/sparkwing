### Fixed

- **cli:** `sparkwing runs stats --sizing` shows how long each job ran
  It measured from a job's first resource sample to its last, so a job that ran
  for 5.2 seconds showed 216ms. The pipeline's own duration was right. Runs
  recorded by earlier versions keep the short time until newer runs replace them.
