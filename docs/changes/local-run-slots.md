### Changed

- **runner:** A busy run no longer keeps other local runs from starting
  The local runner owned at most one active run per CPU, so another run could
  wait outside the machine queue while cores were free. That limit now covers
  only fetching source, compiling the pipeline and planning. Enrolled runners
  still limit active runs to `max_concurrent`.
