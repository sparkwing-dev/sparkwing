# Known limitations

These are the constraints a team moving from GitHub Actions is most likely to hit. Each entry gives the workaround. [Migrate from GitHub Actions](migrate-from-github-actions.md) maps the rest of a
workflow.

## Your machine

### Linux needs a systemd user session

On a systemd host, local runs start their runner through your user manager. On WSL without a session bus, in an SSH
shell without lingering, or in a container, a run cannot start a runner. Run `loginctl enable-linger $USER` once, or
start from a login session; see [running with no daemon](local-execution.md#running-with-no-daemon-available).

### Windows is experimental

Native Windows is experimental and unsupported for production. WSL2 with systemd enabled is the supported way
to run Sparkwing on Windows. Use the [Linux installer](getting-started.md#install).

Native Windows has these limitations:

- The runner service installer supports Linux and macOS only. The controller starts the local runner as a separate background process without login-service supervision.
- Schedule installation records schedules but does not fire them automatically.
- When `sparkwing update` restarts a running controller, the restart has a 20-second drain deadline.
  A held job may make the restart fail after the new binary is installed. This risk still needs a native Windows acceptance run.
- Jobs get no OS resource cap, and process termination has no SIGTERM grace period.
- The Windows arm64 binary has not been tested on native arm64 hardware.

Experimental Go and TypeScript execution needs Git Bash and native tools for the commands a pipeline runs.
See [Windows with Git Bash](local-execution.md#windows-with-git-bash) for execution and acceptance limits.

### Local jobs share your working tree

A run on your machine works in your checkout, not in a fresh clone per job. Build outputs stay in it after the run,
jobs that run at the same time can write the same paths, and a job sees files another job wrote whether or not it
declared `Consumes`. Write each job's outputs under its own directory, such as `dist/<target>`, so one job's
`Artifacts` glob does not pick up another's files. Declare `Consumes` anyway: on Cloud and shared runners each job has
its own workspace and receives only what it consumes. **By design for local runs.**

### A retry cannot repeat uncommitted changes

Sparkwing does not save uncommitted changes, so it refuses to retry a run that started with them. A run recorded by an
earlier version, by a controller from an earlier release or by a pipeline pinned to an earlier engine does not say
whether it did: its retry runs the recorded commit without the changes. Files Git ignores and edits hidden with
skip-worktree or assume-unchanged are not seen as changes. A run also reads
your checkout while it works, so edits made before it finishes can reach its later jobs. Use
`sparkwing run <pipeline> --ref HEAD` for a run that never reads your edits. See
[making a retry safe](local-execution.md#making-a-retry-safe).

### Services and containers need Docker

Service containers and Docker helpers need a Docker daemon on the machine that runs the job. Sparkwing Cloud
provides one per job. **By design.**

## Triggers

### `on:` in `sparkwing.yaml` acts only through the GitHub App

`on.push` and `on.pull_request` start runs only after a team owner enables repository automation in
**Team → GitHub**; see [repository-managed triggers](github-app.md#repository-managed-triggers). Locally, `on:` is
ignored: `sparkwing run` runs any pipeline you name. **By design.**

### Pull requests from forks do not run

A fork's code would run with the runner's credentials in reach, so the GitHub App ignores fork pull requests. Push
the branch to the main repository, or have a maintainer run it with `sparkwing run`.

### Path filters turn a pipeline off

Repository automation skips any pipeline that declares `on.push.paths`, and the preview lists it under `skipped`.
Drop `paths` and skip jobs in code instead: compare `changedFiles` from the Git helpers against your paths in
`SkipIf`.

### Tag and release triggers need a manual subscription

Repository YAML reads only `on.push.branches` and `on.pull_request`. Subscribe a release pipeline to tags or releases
under **Team → GitHub → Advanced** ([manual subscriptions](github-app.md#manual-subscriptions)).

### Run replacement requires an admitted run

Set `max_active_runs: 1` and `eviction: fifo` on a pipeline to cancel its older
run when the next run on that branch is admitted. A push that starts no pipeline
leaves existing runs active. You can cancel one with `sparkwing runs cancel`.
See [active run limits](authoring-pipelines.md#limit-active-runs-per-pipeline-and-ref).

## Secrets and deployments

### No deployment environments

There is no environment object with required reviewers. A repository's pipeline secrets reach a run of any branch of
that repository, and `--shared` secrets reach every team member who can start a run, so treat them as visible to
every editor. Put deploy credentials behind `sparkwing secrets set --only-on <pool>`, and serve that pool with a
`--launcher` runner enrolled with `--trust verified-default`; see [reserved pools](scheduling.md#reserved-pools).

### Approvals are a workflow step, not a security control

An approval pauses a run until someone answers, and the run's own author can approve it. A retry of only the failed
jobs re-runs an approval-gated job without asking again. Protect deploys with reserved pools as above, not with
approvals.

## Runners

### Personal machines never run push or pull request work

A runner enrolled with `--personal` takes only its owner's manual runs. It never takes push, pull request, release or
schedule runs, or any run whose code Sparkwing fetched from the repository. Use Sparkwing Cloud or a shared runner
for CI. **By design.**

### Enroll a shared runner only under a dedicated user

A shared runner runs any pushed branch of its repositories as the OS user it runs under, with that user's SSH keys,
cloud credentials and browser sessions in reach. Use `--personal` on a daily-driver account. Enroll a shared runner
only under a dedicated OS user or VM with its own `HOME` and `SPARKWING_HOME`, scoped with `--repos` to one repository
or to repositories that trust each other:

```bash
sparkwing runners add --runner build-box --repos github.com/acme/app --profile cloud \
  --session-stdin --service-user sw-ci
```

Pipe a team administrator's account session to `--session-stdin`; see
[shared team capacity](self-hosting.md#shared-team-capacity).

See [how runners advertise labels](scheduling.md#how-runners-advertise-labels).

## Toolchains and Docker

### Cloud runners ship only Go and Node

Cloud runners have Go 1.27, Node 22, Docker, Git, make, jq and curl, with no version choice and no other languages.
Your own machines and runners use whatever they have installed, and there is no `setup-*` step. Fetch the version you
need into a cached directory, as in
[setup and toolchains](migrate-from-github-actions.md#checkout-setup-and-toolchains), or run it with `docker run`.

### Docker layer cache does not carry across Cloud jobs

Each Cloud job gets a fresh Docker daemon, so image builds start cold. Use a registry cache with BuildKit's
`--cache-to` and `--cache-from`; see [fast builds](fast-builds.md).

## TypeScript

### TypeScript pipelines on Cloud and shared runners

Remote TypeScript execution is implemented but has had far less use than Go. Try your pipeline on the runners you
will use before you depend on them, and report what breaks.

### TypeScript reference

Most [SDK](sdk.md) pages show Go. The [migration guide](migrate-from-github-actions.md) shows every common feature in
both languages. The generated [TypeScript reference](sdk-typescript-reference.md) lists every exported API.

### `pipeline lint` does not check TypeScript

`sparkwing pipeline lint` reports TypeScript pipelines as unsupported. Run `tsc --noEmit` and
`sparkwing pipeline plan` instead.

### No TypeScript sparks-core blocks

The [sparks-core](sparks-core.md) deploy and release blocks are Go modules. In TypeScript, call the same tools from
shell steps or npm packages.

### No detached child pipelines in TypeScript

`ctx.runPipeline` starts a child and waits for it. Go can also start a child and await it later. Use awaited children
in TypeScript.

## Reporting

### One check run per pipeline

Each GitHub App run posts one `sparkwing/<pipeline>` check with counts and a link. Job names, errors, summaries and
annotations stay in the dashboard, and runs started from the CLI post no check. To require separate checks, split the
work into separate pipelines.

### No failure email

Sparkwing sends no email when a run fails. Subscribe a receiver to [run events](run-events.md), such as the Slack
example there.

### No artifact list in the dashboard

List and download artifacts with `sparkwing runs artifacts`. Artifacts are kept until their run is deleted; there is no
per-artifact retention setting. [Run retention](self-hosting.md#bound-storage-growth) sets when a run is deleted.

## Teams

### Three unpaid teams per account

An account that already owns three teams that are unpaid in the current payment mode cannot create a team or take
ownership of another unpaid one. Each team gets its own free storage and download allowances, so the limit keeps one
person from multiplying them. Teams you already own keep working. To take on another unpaid team, add funds to one
of your unpaid teams or delete or leave one until you own fewer than three unpaid teams; see
[team resource limits](limits.md#team-resource-limits).

## Stability

### The API is pre-1.0

A minor release can change the SDK, CLI or configuration. SDK breaks, wire-format cuts and store schema
changes ship with a migration guide section; other breaks may have only a release note. See
[versioning](versioning.md). **By design until 1.0.**
