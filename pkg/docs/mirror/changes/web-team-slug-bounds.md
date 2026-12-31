### Fixed

- **web:** The new team form accepts a slug of 3 to 30 characters, as the controller does
  The form accepted 2 to 40 characters, so the controller refused some slugs
  after you submitted them. A slug derived from the team name stops at 30
  characters.
