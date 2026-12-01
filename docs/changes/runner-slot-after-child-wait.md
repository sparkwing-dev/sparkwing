### Fixed

- **runner:** Keep a runner claiming after a job's child-run wait ends late
  A runner whose job waits on a child run could stop claiming work until restarted. When the wait
  finished after the job had already ended, the runner took back the job's slot, and nothing released
  it again; a runner with one slot then left ready jobs unclaimed. A wait that ends after its job no
  longer takes a slot, including when the job's context is already cancelled.
