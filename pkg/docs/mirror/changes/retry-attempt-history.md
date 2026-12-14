### Added

- **cli:** List repeated job attempts in `runs status`
  Pretty summary and timeline output list the attempts of each job that ran
  more than once or changed state after its only attempt, with each attempt's
  recorded outcome and reason. A later attempt on the same claim is shown as an
  application retry under the job's retry policy. Run status does not record
  why a job was claimed again or why no further attempt ran.
  When attempt records are missing or inconsistent, the
  attempts are listed without explaining how one led to the next.
