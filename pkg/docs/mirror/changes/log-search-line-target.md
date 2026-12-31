### Fixed

- **dashboard:** A log search result inside a step opens at its line
  The log page counted lines in the order it showed them, and log search counts
  them in the order they were stored. When a job wrote lines outside its steps or
  ran steps in parallel, opening a result could show the wrong line or not scroll
  at all. The page now shows each line's stored number, and lines written outside a
  step appear between the steps they were written between. Log search no longer
  returns or counts the host's own diagnostic records, which the page hides.
