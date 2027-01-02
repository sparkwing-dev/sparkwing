### Added

- **runs:** Run status, run lists and receipts report a code name, or the reason the run has none
  `code_name` is present when the run's code was named; otherwise `code_name_unknown` gives the reason. A run that has not been planned yet shows neither. Two runs with equal names executed the same pipeline code, SDK, engine and build settings. A receipt's hash does not cover these two fields.
- **runs:** TypeScript pipelines and pipelines built with `CGO_ENABLED=1` report `code_name_unknown`
- **runs:** A retry of a planned run reports that run's code name, or its reason for having none
- **api:** Run detail carries `argument_declarations`, the pipeline flags sealed with the run, without the defaults of secret flags

### Changed

- **store (Breaking):** The runs-store schema baseline advances to version 60
  Runs gain two columns for their code name. A starting controller upgrades an existing store in place, and an older binary refuses the upgraded store. See [the migration note](docs/migrations/_unreleased.md#upgrade-the-store-in-place-to-schema-baseline-60).
- **runs (Breaking):** A job of a named run fails before it starts when its host's program is not the program the run named
  This happens when the source, a dependency, the Go version, the platform or a build setting differs between the host that planned the run and the host that runs the job, and when the job's host cannot measure its program. When both programs were measured, the message gives both build IDs and both hosts' Go version, platform and settings. See [the migration note](docs/migrations/_unreleased.md#jobs-fail-when-their-host-built-another-program).
- **cli (Breaking):** `sparkwing run <pipeline> --help` and Tab completion show a pipeline's flags as of an earlier accepted run, and no longer build the pipeline
  The label names the run and its repository. They show no flags when the local controller is not running or when none of the pipeline's newest five runs was accepted. They also show none when the controller cannot be read; help then exits non-zero. Help does not follow the selected source.
- **cli (Breaking):** `pipeline list`, repo info and pipeline-name completion read only the project file
  `pipeline list` no longer lists flags, and its JSON `args` are empty. Short text comes from the project file's `description`.
