### Fixed

- **dashboard:** Log searches say when their results are partial
  Search dropped the rest of a run once it had 10 matches, and moved on to older
  runs. It now shows the first 10 in every job and says how many there are in
  all. When the size or time limit cuts a run short, "Search older runs" searches
  that run again from its start. When one run alone is over the limit, the page
  counts the job logs it could not search, as find-in-run does.
