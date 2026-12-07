### Changed

- **cli:** Skip rehashing an unchanged engine in local runs on Linux.
  `sparkwing` runs and the local controller's runner hash the engine once per
  process on ext2, ext3 or ext4. After that, they skip the hash while the file's
  device, inode, size, modification time and change time stay the same. The
  three ext filesystems share one filesystem number; ext4 is the member tested
  with the real stamper, and ext2 and ext3 are admitted on that basis. The
  shortcut assumes only the host's own user can write the engine; it does not
  prove the bytes are unchanged. Signed policy is still checked on every attempt.
  Every runner, hosted Pods, tmpfs, overlayfs, XFS, Btrfs, ZFS, macOS and
  Windows still hash on every attempt. A local SDK replacement uses its accepted
  retained engine directly instead of comparing it with the installed CLI first.
  `SPARKWING_ENGINE_FULL_VERIFY=1` hashes on every attempt everywhere; no value
  turns hashing off where it is the default. See
  [engine reuse](docs/engine-policy.md#engine-reuse-within-a-process).
