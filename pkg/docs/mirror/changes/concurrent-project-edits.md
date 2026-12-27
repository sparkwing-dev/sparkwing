### Fixed

- **cli:** Concurrent `pipeline new` and `pipeline sparks add`, `delete` and `inflate` commands keep every edit
  Commands run at the same time in one project could all report success while `.sparkwing/sparkwing.yaml`, the
  TypeScript entry file, `.gitignore` or `.sparkwing/go.mod` kept only some of their entries. These commands now
  take turns per project and print a line when they wait for each other. On Linux and macOS the lock is on the
  project directory and adds no file; on Windows it is a file in the sparkwing user config directory, so
  processes with different user profiles still do not take turns.
  `pipeline new` runs its own `go mod tidy` outside the lock, so beside a concurrent `sparks inflate` it can still
  fail with an error; run `go mod tidy` in `.sparkwing` again. `sparks inflate` holds the project lock through `go mod tidy` with no time
  limit. Windows keeps one small lock file for each project path. `pipeline upgrade` and `repos update`
  do not take the lock.
  `sparks inflate` now rewrites `go.mod` under the same file lock the `go` command uses, so a `go` command running
  beside it no longer reads an empty file, and a failed module download reports what `go` printed.
