### Fixed

- **logs:** A run no longer waits a minute when storage refuses a job's log

  When the controller could not store a job's final log record, `sparkwing run` waited about 60 seconds and then reported `logs incomplete: writer_lost`. The runner now marks the log incomplete as soon as the final upload fails, with the reason `upload failed`. The operator log has the full error. The refused output is not stored, and the command exits 3.
