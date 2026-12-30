### Changed

- **runs:** Every waiting job says what holds it and how long it has waited
  A job that has not started now always shows one reason in `status_detail`:
  unfinished dependencies, an approval, a full concurrency group, other jobs of
  its run, the machine queue or no eligible runner. When nothing recorded shows the
  cause, it says `unknown`. `sparkwing runs status` and the
  dashboard count the wait from when the job became ready, and keep the total after
  it starts. A running run in which no job is executing now says so in `runs
  status`, `runs list` and the dashboard's run page. The `admission granted` log line
  reports the whole wait as well as the time in the machine queue. The warning that
  a parent job may be blocking its child now appears in the parent job's log.
