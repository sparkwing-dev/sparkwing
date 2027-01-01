### Changed

- **sdk + cli:** New TypeScript pipelines select `@sparkwing/sdk` 0.76.1
  The SDK strips a trailing slash from a cache directory scope with a pattern
  that cannot backtrack. Declared caches are unchanged.
