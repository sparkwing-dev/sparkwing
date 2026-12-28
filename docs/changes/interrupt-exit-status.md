### Fixed

- **cli:** An interrupted command no longer sometimes exits 1
  After Ctrl-C during a pipeline compile, `pipeline new` or a sparks command, the
  CLI could exit 1 before its own interrupt signal took effect, so a calling
  script or supervisor saw a failure instead of an interrupt.
