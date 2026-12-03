### Changed

- **controller:** The store reuses locked credential-chain reads within one transaction. Expiry and resource fences are still checked on each use, and the change adds no revocation delay.
