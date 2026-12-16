### Fixed

- **cli:** Show a failed job's final attempt reason when the job records none
  A job that failed at the cap of three disruptions left the `DETAIL` column of
  plain and pretty `sparkwing runs status` empty, because only its attempts
  recorded `agent_lost`. The column now shows the final attempt's recorded
  reason when complete attempt history ties that attempt to the job's final
  attempt number and claim generation. JSON output is unchanged.
