### Changed

- **controller:** Reuse a credential chain verified under the write transaction's own locks until that transaction writes a table verification reads, so a hosted heartbeat sends about a fifth fewer database statements; revocation timing is unchanged
