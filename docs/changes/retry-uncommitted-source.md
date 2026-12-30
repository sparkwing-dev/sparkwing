### Fixed

- **cli + controller:** Retrying a local run that started with uncommitted changes is refused instead of silently running different code.
  Sparkwing does not save the changes, so the retry ran whatever the checkout held at that moment or, after a new commit, the original commit without them.
  A run now records whether its checkout had staged, unstaged or untracked changes, including in submodules, when it was submitted, as `uncommitted_changes`.
  `runs retry` and the retry API refuse such a run and say to start a new one. The failure summary and the dashboard's run page no longer offer a retry for it.
  Retrying a run that started clean now always runs its commit. If the checkout has changed since, the retry and its same-revision child runs use a separate checkout of that commit, without ignored files such as `node_modules`; an unchanged checkout is still read in place.
  Automatic attempts within a run are unaffected.
  Runs from an earlier version, from a controller of an earlier release, or from a pipeline pinned to an earlier engine do not carry the fact. Their retries are still accepted, and run the recorded commit without any uncommitted changes the run had.
  If you downgrade the controller, it can still show runs that carry the fact, but refuses to plan or retry them with `sealed run inputs differ`; start a new run instead. See [making a retry safe](docs/local-execution.md#making-a-retry-safe).
