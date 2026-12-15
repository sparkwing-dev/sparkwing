### Fixed

- **cli:** Run managed hook pipelines in their documented admission class
  Managed pre-commit and pre-push runs default to interactive. Post-commit
  runs default to batch. Pipeline code and the operator's allowed classes
  still take precedence. See [admission](docs/admission.md#workload-classes).
  Run `sparkwing pipeline hooks install` in each checkout to refresh its
  hooks. Until then, `sparkwing pipeline hooks status` reports the hooks as
  modified and runs keep their ordinary class. An older local controller,
  or an older local runner that keeps serving after an upgrade, also keeps
  the ordinary class.
