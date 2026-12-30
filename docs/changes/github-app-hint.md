### Fixed

- **cli:** Scaffolded GitHub triggers point at the GitHub App
  The hint and YAML comments named a repository webhook, which the controller
  does not accept. The push comment also suggested a `paths` filter. The App skips
  a pipeline that has one, so delete it from pipelines you scaffolded earlier. See
  `docs/github-app.md`.
