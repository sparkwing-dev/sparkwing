### Changed

- **logs:** Attached local runs wait for committed log output between reads
  A current CLI resumes from the same cursor when new output arrives. The CLI
  keeps its polling cadence when a controller cannot hold the request.
