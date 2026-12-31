### Fixed

- **cli:** A failed controller request says what failed and why
  Errors that left it out now name the method and route, the byte where a
  malformed refusal broke, the refused run, job or claim name, and the run whose
  logs were not recorded.
