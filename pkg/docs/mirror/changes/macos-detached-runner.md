### Changed

- **runner:** macOS local runners are ordinary background processes instead of launchd jobs
  Every runner was a new launchd job, and launchd kept its entry after it exited.
  Now there is no entry to leave behind, even after a crash. A runner still
  outlives its controller. One still active during the upgrade can leave a last
  entry, which disappears when you log out.
- **runner:** macOS jobs no longer always run in the desktop login session
  They now have the session and environment of whatever started the controller,
  and launchd no longer adds variables such as `SSH_AUTH_SOCK`. Jobs can lose
  access to the login keychain if the controller was first started over SSH. Run
  `sparkwing daemon install`, or start the controller from the desktop. An
  installed controller is unaffected.
- **runner:** Runners on Windows and on Linux without systemd start in the Sparkwing home
