### Fixed

- **dashboard:** Actions on the run page always apply to the run you selected
  After you switched runs, the Run form could still start the previous run's
  pipeline, a half-confirmed Cancel could cancel the new run, and an approval
  comment stayed in the box. Selecting another run now clears all of these,
  along with the find-in-run search.
