### Fixed

- **cli:** `sparkwing queue -o plain` quotes text that holds a tab, newline or terminal escape
  Such text in a pipeline or repository name shifted columns and added rows.
