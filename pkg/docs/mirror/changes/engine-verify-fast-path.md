### Changed

- **runner + cli:** Skip rehashing an unchanged engine on single-user Linux hosts.
  Local runs, the local controller's runner and personal runners on ext4 hash the
  engine once per process. After that, they skip the hash while the file's
  device, inode, size, modification time and change time stay the same. That
  shortcut assumes only the host's own user can write the engine; it does not
  prove the bytes are unchanged. Signed policy is still checked on every attempt.
  Shared and `--service-user` runners, hosted Pods, tmpfs, overlayfs, XFS, Btrfs,
  ZFS, macOS and Windows still hash on every attempt. A local SDK replacement
  uses its accepted retained engine directly instead of comparing it with the
  installed CLI first. `SPARKWING_ENGINE_FULL_VERIFY=1` hashes everywhere, and
  `0` opts a shared runner into the shortcut. See
  [engine reuse](docs/engine-policy.md#engine-reuse-within-a-process).
