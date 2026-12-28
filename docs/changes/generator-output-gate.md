### Security

- **runner:** Generator output waits for the generator's secret declarations
  A generator's log lines were written before the host knew which of its
  arguments were secret, so a generated secret default could be stored in the
  log unmasked. The host now holds that output until the generator returns its
  declarations and masks it with them. Output from a generator that fails is
  withheld. The host holds up to 8 MiB for each process, drops anything past
  that, and logs how many records it dropped.
