### Fixed

- **cli:** Publishing a local run is no longer cut off after 45 seconds
  That limit covered every upload together, so large outputs or logs failed. Each
  output now has 15 minutes to upload, and so does the whole publication of a
  detached run. The command says when publishing starts and how to stop it.
