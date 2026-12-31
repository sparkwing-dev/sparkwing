### Removed

- **pipelines (Breaking):** A TypeScript pipeline's npm lockfile must use `lockfileVersion` 2 or 3
  npm 7 and later write these versions. For an older lockfile, run
  `npm install --package-lock-only` in `.sparkwing`. A version 2 lockfile's
  separate `dependencies` section is no longer compared.
