### Changed

- **release:** Limit the stale-docs exception to manual runs and record it on the tag
  Only manual release runs can pass `--allow-stale-docs`. When a cut uses the
  exception, its annotated release tag records the exact `cut:documented:published`
  tuple.
