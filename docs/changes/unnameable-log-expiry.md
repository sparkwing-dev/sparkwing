### Fixed

- **logs:** A log whose name the filesystem cannot hold no longer stops log expiry

  Deleting the expired log of a job whose name exceeds the filesystem limit failed on every maintenance pass. Its bytes stayed counted against storage, and the pass stopped before its remaining work.
