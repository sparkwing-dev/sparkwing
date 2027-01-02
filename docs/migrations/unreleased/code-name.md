## Upgrade the store in place to schema baseline 60

Starting the new controller adds `code_name` and `code_name_unknown` to the runs table, and one index to a SQLite store, in one transaction. A SQLite store is first copied beside itself; back up a PostgreSQL store yourself. Runs already accepted or finished report `code_name_unknown`; queued runs are decided when they are accepted. An older binary refuses the upgraded store, so upgrade clients, runners and controllers together.

## Jobs fail when their host built another program

A run's code is named once, when its plan is sealed. Every job then compares the program its own host built with the one the run named, and fails before its first step when they differ:

    built code changed: this host's program is <build ID> built with go1.26.2 linux/amd64, the run's program is <build ID> built with go1.26.3 darwin/arm64; the Go version, platform or build settings differ

Causes: the source or a dependency changed between the run's planning and the job's build (also on one machine, for example a retry after an edit or after a Go upgrade); or the two hosts have another Go version, platform, processor-level setting, build tags or `GOFLAGS`. Give every host that can run jobs of one run the same of each. Runs whose code has no name (TypeScript, cgo) are not compared.

## Pipeline flags in help and completion come from an earlier run

`sparkwing run <pipeline> --help` and Tab completion no longer build the pipeline. They show the flags sealed in the newest accepted run among the pipeline's five newest runs on the local controller, labelled `as of run #N in <repository>`. Run a pipeline once to see its flags. `pipeline show` still builds the pipeline in the checkout and shows its flags; it takes no `--ref` or `--commit`.
