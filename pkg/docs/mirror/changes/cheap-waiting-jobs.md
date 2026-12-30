### Changed

- **admission:** Jobs waiting for this machine no longer slow the controller down
  Every change to the queue used to answer every waiting job and recheck every
  job's process for each of them. With 512 waiting jobs one change took about
  730 ms of CPU; it now takes about 6 ms.
