### Fixed

- **Local runs:** Jobs of a `--ref` run that the machine's runner claims work in the run's checkout.
  They see the files earlier jobs of the run left there, as owner-run jobs already did. The checkout
  remains available to later claims and is removed when the run's history is retired.
