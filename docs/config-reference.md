<!-- GENERATED from the sparkwing.yaml schema structs (pkg/projectconfig) by internal/configref. Do not edit by hand; regenerate with `bash bin/gen-config-docs.sh`. -->
<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->
# Config reference

Every key in `.sparkwing/sparkwing.yaml`, generated from the Go structs the config parser decodes. Any other key is refused. `Required` reflects whether the field may be omitted. A `sparkwing.yaml` larger than 1 MiB is refused before it is parsed. See [machine config](machine-config.md) for controller profiles and [spark libraries](sparks.md) for library configuration.

## Top level

| Field | Type | Required | Description |
|---|---|---|---|
| `allow_secret_files` | `[]string` | no | AllowSecretFiles names repository-relative upload exceptions. Secret-value scanning still applies. |
| `defaults` | `Defaults` | no | Defaults applies to every pipeline in the repository. |
| `pipelines` | `[]Pipeline` | no | Pipelines lists the pipelines this repository can run. |
| `sparks` | `[]Spark` | no | Sparks pins shared pipeline libraries. |

## `defaults`

| Field | Type | Required | Description |
|---|---|---|---|
| `cancellation` | `Cancellation` | no | Cancellation applies to pipelines that omit their own policy. |
| `run` | `RunRestrictions` | no | Run limits where every pipeline may run. |
| `args` | `map[string]string` | no | Args supplies argument defaults keyed by CLI flag name. A pipeline's own args override them key by key. |
| `guards` | `Guards` | no | Guards applies to pipelines that omit their own guards. |
| `requires` | `[]string` | no | Requires applies to pipelines that omit their own requires. |
| `prefers` | `[]string` | no | Prefers applies to pipelines that omit their own prefers. |

## `cancellation`

| Field | Type | Required | Description |
|---|---|---|---|
| `max_active_runs` | `int` | no | MaxActiveRuns limits queued and running invocations of one pipeline on the same ref. |
| `eviction` | `string` | no | Eviction selects which active runs to cancel at capacity. fifo evicts in admission order. |

## `run`

| Field | Type | Required | Description |
|---|---|---|---|
| `route` | `string` | no | Route accepts only local, which makes `sparkwing run` refuse --route cloud and --route burst. |
| `local_secrets` | `[]string` | no | LocalSecrets lists secret names for readers and has no effect. The machine's run.routing.local_secrets decides which secrets resolve on the submitting machine. |

## `guards`

| Field | Type | Required | Description |
|---|---|---|---|
| `when` | `[]string` | no | When refuses the run unless every token matches. Tokens are `where:local`, `where:controller`, `arg:<flag>=<value>`, `git:branch=<name>` and `git:branch=default`. An `arg:` token reads the arguments the run executes with, defaults included. |
| `unless` | `[]string` | no | Unless refuses the run when any token matches. It takes the same tokens as when. |

## Pipeline entry (a `pipelines:` list item)

| Field | Type | Required | Description |
|---|---|---|---|
| `cancellation` | `Cancellation` | no | Cancellation bounds active standalone runs of this pipeline on each branch. It replaces this project's default. |
| `run` | `RunRestrictions` | no | Run limits where this pipeline may run. |
| `name` | `string` | **yes** | Name is the invocable name (`sparkwing run <name>`), independent of the SDK registration key. It must match `^[A-Za-z0-9][A-Za-z0-9._-]*$`. |
| `entrypoint` | `string` | **yes** | Entrypoint is the key the SDK registered this entry's pipeline under, such as sparkwing.Register("Deploy", ...). |
| `description` | `string` | no | Description is the one-line summary surfaced by `pipeline list`. |
| `hidden` | `bool` | no | Hidden omits the entry from default `pipeline list` output. `list --all` shows the entry, and `sparkwing run` accepts its exact name. |
| `source` | `string` | no | Source selects the Git ref to compile. Jobs still execute in the submitted checkout. |
| `profile` | `string` | no | Profile pins the pipeline to one controller profile. `sparkwing run` refuses the pipeline, and `sparkwing pipeline trigger` requires --profile with this name. |
| `args` | `map[string]string` | no | Args supplies argument defaults keyed by CLI flag name. They rank above a field's `default` tag and below a flag on the command line. |
| `guards` | `Guards` | no | Guards refuses a run before any step starts, depending on where it was dispatched, its arguments and its git branch. It replaces the whole default block, even when empty. |
| `requires` | `[]string` | no | Requires lists runner labels every job in the pipeline needs, added to the job's own. |
| `prefers` | `[]string` | no | Prefers lists runner labels that rank eligible runners for every job in the pipeline. It replaces a job's own preference. |
| `source_files` | `[]string` | no | SourceFiles names untracked files to add when a run uploads this checkout to Cloud. The machine's run.routing.source_files must also approve each one. |
| `on` | `Events` | no | On declares the triggers that start this pipeline. Without it, the pipeline runs only by name. |
| `placement` | `Placement` | no | Placement orders where repository-proven runs of this pipeline place their jobs. Only the verified default-branch copy takes effect. |
| `jobs` | `map[string]JobOverride` | no | Jobs holds per-job overrides keyed by job ID. |

## Triggers (`on:`)

| Field | Type | Required | Description |
|---|---|---|---|
| `push` | `PushEvent` | no | Push fires on a git push the controller receives via webhook. |
| `pull_request` | `PullRequestEvent` | no | PullRequest fires on a GitHub pull_request event the controller receives via webhook. The run checks out the PR head; base ref and PR number reach the pipeline on RunContext.Trigger.PullRequest. |
| `schedule` | `[]Schedule` | no | Schedule lists the cron cadences that fire the pipeline. |
| `pre_commit` | `Hook` | no | PreCommit fires from the installed git pre-commit hook. Write it as an empty mapping, {}. |
| `pre_push` | `Hook` | no | PrePush fires from the installed git pre-push hook. Write it as an empty mapping, {}. |
| `post_commit` | `Hook` | no | PostCommit fires from the installed git post-commit hook, after the commit is recorded, and never blocks the commit. Write it as an empty mapping, {}. |

## `on.push`

| Field | Type | Required | Description |
|---|---|---|---|
| `branches` | `[]string` | no | Branches filters repository automation with Go path.Match globs. |
| `paths` | `[]string` | no | Paths requires complete changed-file evidence; repository automation refuses declarations with this filter. |

## `on.pull_request`

| Field | Type | Required | Description |
|---|---|---|---|
| `actions` | `[]string` | no | Actions defaults to opened, synchronize, and reopened. Repository automation also supports closed and ready_for_review. |
| `branches` | `[]string` | no | Branches filters the pull request's base branch with Go path.Match globs. |

## `on.schedule` list item

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | no | Name distinguishes several cadences on one pipeline and appears in `sparkwing schedules list` as <repo>/<pipeline>/<name>. Required once a pipeline declares more than one entry. A lone entry is named "default". The name matches `^[a-z0-9][a-z0-9-]*$` and is at most 40 characters. |
| `cron` | `string` | **yes** | Cron is a five-field cron expression (minute hour day-of-month month day-of-week) with the usual lists, ranges, steps, month and day names, and the @hourly/@daily/@weekly/@monthly/@yearly aliases. |
| `where` | `string` | **yes** | Where says which side fires this entry: "local" fires from a host that armed it with `sparkwing schedules install`, "controller" from a controller it was installed on. Declare one entry per side to fire from both. |
| `tz` | `string` | no | TZ is the IANA zone the expression is read in, such as America/Denver. Default UTC. The word "local" means the zone of the host that runs the schedule. |
| `overlap` | `string` | no | Overlap decides what happens when the cadence comes due while the previous scheduled run is still running: "skip" (default) records the fire as skipped, "queue" launches it and lets admission order it. |
| `catch_up` | `string` | no | CatchUp is how long after its due minute a fire may still happen when the host was asleep or the timer was late, as a Go duration from 2m to 24h. Default 1h. The parser refuses a value outside that range. A due minute older than the window is recorded as missed. |
| `args` | `map[string]string` | no | Args supplies argument values for this cadence's runs, keyed by CLI flag name. They rank above the pipeline's args and below a host's own override for the schedule. |

## `placement`

| Field | Type | Required | Description |
|---|---|---|---|
| `prefer` | `[]PlacementTier` | no | Prefer lists the tiers in order. A target that is not listed never runs the job, and an empty list keeps the routing the job has without placement. |

See [repository placement](scheduling.md#repository-placement) for targets, holds, default-branch policy and per-job replacement rules.

## `placement.prefer` list item

| Field | Type | Required | Description |
|---|---|---|---|
| `target` | `string` | **yes** | Target is team, name=<runner>, cloud or github-actions. |
| `labels` | `[]string` | no | Labels narrows a team or name= tier to runners with these labels. |
| `hold` | `string` | no | Hold is how long later tiers wait for this one, as a Go duration. Default 0s. |
| `workflow` | `string` | no | Workflow is a github-actions tier's approved workflow file under .github/workflows/. |
| `runner` | `string` | no | Runner is a github-actions tier's hosted runner image. |

## `jobs.<job-id>`

| Field | Type | Required | Description |
|---|---|---|---|
| `placement` | `Placement` | no | Placement replaces the pipeline's placement for this job. |

## `sparks` list item

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | no | Name is an advisory display label. |
| `source` | `string` | **yes** | Source is the library's Go module path. |
| `version` | `string` | **yes** | Version is an exact tag, a semver range or latest. |

