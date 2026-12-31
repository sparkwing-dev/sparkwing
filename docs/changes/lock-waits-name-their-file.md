### Fixed

- **cli:** A command that waits to change your settings says so
  While another command held the settings file, `profiles set`, `login` and other
  commands that save settings looked hung. After one second they now name the file
  they wait for.
- **cli:** Ctrl-C ends a run that waits for a locked module file
  A run that waited for another command, such as `go`, to release a Go module file
  said nothing and ignored the first Ctrl-C. After one second it now names the file,
  and Ctrl-C stops it. `pipeline upgrade` and `pipeline sparks inflate` name the file
  too.
