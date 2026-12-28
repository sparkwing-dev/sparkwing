### Fixed

- **logs:** A log whose name the filesystem cannot hold no longer stops log expiry

  Expiry failed on every maintenance pass for a log recorded under a job name longer than the filesystem allows. Its bytes stayed counted against storage, and the pass stopped before its remaining work.
