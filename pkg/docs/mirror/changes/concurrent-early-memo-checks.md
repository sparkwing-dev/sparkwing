### Changed

- **cache:** Let up to four jobs per process check memos before machine admission
  Early checks share one preparation slot so a busy machine can resolve
  several warm hits without starting several unreserved builds. Jobs that
  cannot enter an early check wait for normal admission.
