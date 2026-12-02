### Changed

- **runner + cli:** Skip rehashing an unchanged engine on each job attempt.
  A host process hashes the engine once, then skips the hash while the file's
  device, inode, size, modification time and change time stay the same. Signed
  policy is still checked on every attempt. A local SDK replacement uses its
  accepted retained engine directly instead of comparing it with the installed
  CLI first. This trusts file metadata instead of bytes, so a same-user process
  that edits the engine through a shared memory mapping can go unnoticed. Set
  `SPARKWING_ENGINE_FULL_VERIFY=1` to hash on every attempt. Windows and
  network filesystems always hash. See
  [engine reuse](docs/engine-policy.md#engine-reuse-within-a-process).
