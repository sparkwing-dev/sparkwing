### Fixed

- **cli + controller:** Retrying a local run that started with uncommitted changes is refused instead of silently running different code.
  Sparkwing does not save the changes, so the retry ran whatever the checkout held at that moment or, after a new commit, the original commit without them.
  A run now records whether its checkout had staged, unstaged or untracked changes when it was submitted, as `uncommitted_changes`.
  `runs retry`, the retry API and the dashboard refuse such a run and say to start a new one, and the failure summary no longer suggests a retry for it.
  Retrying a run that started clean now always runs its commit. If the checkout has changed since, the retry and its same-revision child runs use a separate checkout of that commit, without ignored files such as `node_modules`; an unchanged checkout is still read in place.
  Automatic attempts within a run are unaffected. Runs recorded by earlier versions do not carry the fact: they can still be retried, and run the recorded commit without any uncommitted changes they had.
  A controller from an earlier release still accepts these runs, but does not record the fact, so it does not refuse their retries. See [making a retry safe](docs/local-execution.md#making-a-retry-safe).
