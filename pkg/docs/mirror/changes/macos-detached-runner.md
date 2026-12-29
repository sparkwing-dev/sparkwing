### Changed

- **runner:** macOS local runners are ordinary background processes instead of launchd jobs
  Every runner was a new launchd job, and launchd kept its entry after it exited.
  Now there is no entry to leave behind, even after a crash. A runner still
  outlives its controller, and has the same login session and keychain access as
  the controller that started it. A runner still active during the upgrade can
  leave one last entry, which disappears when you log out.
