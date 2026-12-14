### Added

- **cli:** List repeated job attempts in `runs status`
  Pretty summary and timeline output list the attempts of each job that ran
  more than once or changed state after its only attempt, with each attempt's
  recorded outcome and reason. A later attempt on the same claim is shown as an
  application retry under the job's retry policy. A later claim, and the job's
  end after its last attempt, are shown without a cause, because run status
  does not record one. When attempt records are missing or inconsistent, the
  attempts are listed without explaining how one led to the next.
