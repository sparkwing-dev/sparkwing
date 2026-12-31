### Fixed

- **controller:** A stored compute limit that is not an integer no longer reads as unlimited
  The controller logged a warning and applied no limit. It now refuses the
  requests that read limits until an operator sets that limit again. A stored
  negative limit is refused the same way.
