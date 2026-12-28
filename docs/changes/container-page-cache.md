### Fixed

- **admission:** Cached files no longer count as used memory in a container with a memory limit
  A build that read many files filled the page cache, and the admission daemon
  took it for memory in use. An enrolled runner could stop claiming jobs. Cache
  the kernel can drop now counts as free, as it does outside a container. This
  applies to cgroup v2.
