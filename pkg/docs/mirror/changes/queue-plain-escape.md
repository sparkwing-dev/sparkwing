### Fixed

- **cli:** `sparkwing queue list -o plain` prints a value that holds a tab, newline or terminal escape as a Go double-quoted string
  Such text in a pipeline or repository name shifted columns and added rows.
