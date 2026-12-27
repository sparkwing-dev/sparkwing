### Fixed

- **cli:** Commands that edit a project's files at the same time keep every edit
  Concurrent `pipeline new` and `pipeline sparks add`, `delete` and `inflate` commands could all report success while
  `.sparkwing/sparkwing.yaml`, the TypeScript entry file, `.gitignore` or `.sparkwing/go.mod` kept only some of their
  entries. `pipeline upgrade` and `repos update` could overwrite an edit made beside them. These commands now take
  turns per project and print a line when they wait for each other. On Linux and macOS the lock is on the project
  directory and adds no file. On Windows it is a small file per project path in the sparkwing user config directory,
  so processes with different user profiles still do not take turns.
  `pipeline new`, `sparks inflate` and the bump in `repos update` hold the lock while `go` or `npm` resolves
  dependencies, and stop with an error after ten minutes.
  Sparkwing now changes `go.mod` and `go.sum` under the same file lock the `go` command uses, so neither overwrites
  the other's edit and `go` no longer reads an empty file. `repos update` leaves both files alone, and says so, when
  one was edited after its bump. A failed module download reports what `go` printed.
  An interrupted edit no longer leaves `sparkwing.yaml`, the TypeScript entry file or the sparks lines in
  `.gitignore` part written.
  `repos update --in-place` does not take the lock. An edit made while `repos update` compiles pipelines before its
  bump is still reverted by a dry run or a failed update.
