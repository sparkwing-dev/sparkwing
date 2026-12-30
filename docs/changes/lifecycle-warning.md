### Fixed

- **controller:** The startup warning about a log lifecycle rule now starts `could not confirm the log lifecycle rule`
  It said `log lifecycle backstop rule missing` even when the controller could not
  read the rules. An alert that matches the old text must match the new one.
