### Changed

- **Local admission:** The auto CPU burst lane can start a job of any class
  that requests at most one core before machine-size clamping and has at
  least three qualifying samples with a p99 of at most 30 seconds. Local
  backfill also uses this history after at least three samples, subject to
  the blocked job's delay budget. Samples are successful jobs with one
  positive-duration local attempt in the latest 20 previous finished
  execution runs of the same repository and pipeline in the machine's
  Sparkwing home. Duration covers attempt start to exit, including setup
  inside the attempt. It excludes admission wait and source acquisition.
