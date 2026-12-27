### Changed

- **plan (Breaking):** Planning refuses job names whose logs a filesystem cannot store
  A job's name is a directory in its stored log path. When the controller
  stored logs on a filesystem, a name that was too long, or two names in one
  run that differed only by letter case on macOS or Windows, lost the job's
  output and the run exited 3. Sparkwing now refuses both with `plan_invalid`
  before any job starts, and the error names the jobs to rename. Generated
  jobs are refused when their generator returns; that failure is also
  `plan_invalid`, but like every generator failure it withholds the details.
  The refusal also applies where these names used to work: controllers that
  store logs in S3 or on a case-sensitive filesystem. Pipelines on an
  unchanged SDK pin are affected when they pick up the newer engine. Runs
  already in progress across an upgrade keep the names they were accepted with.
  Retrying an older run whose plan has such a name is refused; rename the job
  and start a new run. If only generated names break the rules, the retry is
  admitted and then refused when the generator returns them. See
  [job names](docs/pipelines.md#job-names).
