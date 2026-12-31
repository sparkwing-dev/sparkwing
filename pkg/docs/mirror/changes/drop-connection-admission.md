### Removed

- **daemon (Breaking):** The local controller no longer listens on `d.sock` or answers connection-based admission
  That socket only told pipeline binaries and runners from before v0.70.0 to
  upgrade. They now find no controller. Raise such a repository's pin with
  `sparkwing pipeline upgrade`, and install the current `sparkwing-runner`.
  v0.99.0 uses `api.sock` and is not affected. `sparkwing daemon events --explain`
  no longer describes `handshake_refused` records.
