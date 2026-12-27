### Fixed

- **logs:** A log whose upload fails is marked incomplete with a cause instead of waiting a minute for `writer_lost`

  A job name longer than the filesystem allows, or two job names that differ only by letter case on a case-insensitive filesystem, made `sparkwing run` wait about 60 seconds and then report `logs incomplete: writer_lost`. The runner now marks the log incomplete as soon as its final upload fails. When the controller stores logs on a filesystem, the reason says whether the name is too long or already taken. The refused output is still not stored, and the command still exits 3.
