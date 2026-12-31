### Removed

- **api (Breaking):** The launcher format headers are gone
  The controller no longer reads `X-Sparkwing-Claim-Source-Format` or
  `X-Sparkwing-Launcher-Sync-Format`. A Cloud launcher gets the compact answers
  they asked for without asking: `bootstrap_source` on a job claim when the store
  holds one, and `activated_v1` for an activated job. See the
  [migration guide](docs/migrations/_unreleased.md#update-the-cloud-launcher-with-the-controller).
