### Changed

- **charts:** Pin the warm-capacity placeholder image by digest
  `warmCapacity.image` in `sparkwing-full` 0.4.4 names the multi-architecture
  digest of `registry.k8s.io/pause:3.10`, so every node pulls the same image.
