### Fixed

- **cli:** Commands that edit a project's files at the same time keep every edit
  Concurrent `pipeline new` and `pipeline sparks add`, `delete` and `inflate` commands could all report success while
  `.sparkwing/sparkwing.yaml`, the TypeScript entry file, `.gitignore` or `.sparkwing/go.mod` kept only some of their
  entries. `pipeline upgrade` could overwrite an edit made beside it. These commands now take turns per project and
  print a line when they wait for each other. On Linux and macOS the lock is on the project directory and adds no
  file. On Windows it is a small file per project path in the sparkwing user config directory, so processes with
  different user profiles still do not take turns.
  `pipeline new` and `sparks inflate` hold the lock while `go mod tidy` or `npm install` resolves dependencies. That
  command is stopped after ten minutes, and the error says what to run to finish.
  These commands now change `go.mod` and `go.sum` under the same file lock the `go` command uses, so neither
  overwrites the other's edit and `go` no longer reads an empty file. `pipeline upgrade` therefore writes both files in
  place instead of replacing them, so killing it during the write can leave one part written.
  A failed module download reports what `go` printed.
  Not covered: `repos update` does not take the lock, and a dry run or failed update still restores `go.mod` and
  `go.sum` over an edit made beside it.
