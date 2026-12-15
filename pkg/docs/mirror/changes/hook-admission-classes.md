### Fixed

- **cli:** Run managed hook pipelines in their documented admission class
  Runs that a managed pre-commit or pre-push hook starts are interactive, and
  post-commit runs are batch, as [admission](docs/admission.md#workload-classes)
  describes. They previously ran as `normal`. Pipeline code and the operator's
  allowed classes still take precedence. Run `sparkwing pipeline hooks install`
  in each checkout to rewrite its hooks; until then `pipeline hooks status`
  reports them as modified and their runs stay `normal`. A local controller
  from an earlier release also keeps them `normal` until
  `sparkwing daemon restart` or `sparkwing update` restarts it.
