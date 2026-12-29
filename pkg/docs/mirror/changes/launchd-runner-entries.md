### Fixed

- **runner:** Local runners on macOS no longer leave dead entries in `launchctl list`
  launchd kept one `sparkwing-runner-*` entry, with the environment that runner
  started with, for every runner that exited. A runner now removes its entry as it
  exits, and the controller removes the entry of one that crashed. Entries that
  earlier versions left disappear when you log out.
