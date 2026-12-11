### Changed

- **Local admission:** The auto CPU burst lane can start a job of any class
  with a charge of at most one core, at least three qualifying samples, and
  a p99 of at most 30 seconds. Samples come from finished, successful jobs
  with one positive-duration local attempt in the pipeline's latest 20
  runs in the machine's Sparkwing home. Duration covers attempt start to
  exit, including setup inside the attempt. It excludes admission wait
  and source acquisition.
