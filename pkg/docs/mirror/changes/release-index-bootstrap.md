### Removed

- **release:** `verify-release` no longer accepts `--bootstrap-index`, and the release workflow has no `bootstrap_index` input
  Both existed for the one move from an unsigned version index to a signed one.
  Publishing now always checks the existing index against its signature.
