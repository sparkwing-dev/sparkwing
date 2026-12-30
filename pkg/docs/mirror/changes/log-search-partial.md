### Fixed

- **dashboard:** Log searches no longer pass off partial results as complete
  Search dropped the rest of a run once it had 10 matches, and moved on to older
  runs. It now shows the first 10 in every job and says how many there are in
  all. A run cut short by the search's size or time limit is searched again on
  the next page, unless it was the first one on its page. Both Search and find-in-run say how many job logs could not be
  read.
