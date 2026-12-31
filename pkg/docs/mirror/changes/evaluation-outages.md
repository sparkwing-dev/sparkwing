### Fixed

- **runner:** An outage no longer counts as a failed `SkipIf` check or generator
  When Sparkwing cannot start the check or generator, for example because the
  controller is unreachable, it now tries again up to the usual limit for lost
  work. The run's log says why. Code that ran and failed still fails at once.
