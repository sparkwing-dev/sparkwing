# sparkwing

[![CI](https://github.com/sparkwing-dev/sparkwing/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/sparkwing-dev/sparkwing/actions/workflows/ci.yaml)

Pipelines as Go or TypeScript code. The public CLI + SDK for sparkwing.

> **Status:** pre-release. Tester binaries are available; APIs may change.

## Two paths

**Local.** Sparkwing is a program on your machine. It compiles
`.sparkwing/`, runs each job as a host subprocess, keeps state in SQLite
under `~/.sparkwing/`, and serves its own dashboard. No account and no
cloud. After one successful run, a pipeline whose sparks are pinned to
exact tags runs with the network unplugged; `latest` pins, controller
profiles, your own steps' downloads, and `sparkwing update` still need it
([the whole boundary](docs/getting-started.md#offline-after-the-first-build)).

**Sparkwing Cloud.** The hosted controller. A controller gives a team one
dashboard, one run history, and one queue that its runners claim from.
`sparkwing profiles add --controller URL --token-stdin` stores the
token you were given and writes the profile, and reaches any controller you
can reach, including one your team runs.

Repository [placement tiers](docs/scheduling.md#repository-placement) can prefer
team runners, then allow Cloud or approved GitHub Actions fallback. Run status
shows waiting tiers and dispatch history. Runner labels are bound to enrollment;
personal runners serve only their owner's manual runs. See
[runner enrollment](docs/scheduling.md#how-runners-advertise-labels).

Hosting your own bucket, database, or controller is an
[advanced deployment](docs/getting-started.md#advanced-deployments), not a
step on either path.

## Install

Native Windows is experimental and unsupported for production. WSL2 with
systemd enabled is the supported way to run Sparkwing on Windows. Use the Linux
installer below. See [known limitations](docs/known-limitations.md#windows-is-experimental)
for native Windows limits.

```sh
curl -fsSL https://sparkwing.dev/install.sh | sh
```

Drops `sparkwing` into `~/.local/bin`. Detects your OS/arch and pulls
the matching release binary from
[GitHub Releases](https://github.com/sparkwing-dev/sparkwing/releases/latest).

For a specific version: `curl -fsSL https://sparkwing.dev/install.sh | sh -s -- --version vX.Y.Z`.

The script verifies the release signature over `SHA256SUMS` and over the
binary before installing either, and installs nothing that fails. It
needs OpenSSL 3.0 or newer.

Building from source via `go install` is supported, but the Next.js
dashboard bundle is a generated artifact and is not checked into the
repository, so a source build will refuse to open `sparkwing dashboard open`
with a clear message. Use a release binary for the dashboard, or
generate the bundle locally first (`bash bin/build-web.sh && go install
./cmd/sparkwing` from a sparkwing checkout).

## Quick start

```sh
mkdir my-pipelines && cd my-pipelines
git init
sparkwing pipeline new --pipeline hello

# Edit .sparkwing/jobs/hello.go to taste, commit, then run it
git add -A && git commit -m "add hello pipeline"
sparkwing run hello

# Sign in to the local dashboard on 127.0.0.1:4343
sparkwing dashboard open    # one-time browser sign-in link
```

For TypeScript, use `--template typescript`; it writes the npm lockfile, so
you can run the pipeline straight away and commit `.sparkwing/` with it. See the
[TypeScript quick start](docs/getting-started.md#quick-start).

Moving a GitHub Actions workflow? Start with
[Migrate from GitHub Actions](docs/migrate-from-github-actions.md) and
[known limitations](docs/known-limitations.md).

When a team should see the same runs, connect the machine to a
controller:

```sh
sparkwing profiles add --controller https://api.sparkwing.example --token-stdin
```

It stores the token on stdin in `~/.config/sparkwing/config.yaml` and
prints the saved connection metadata with its credential redacted. A team
administrator supplies an existing member credential. See
[getting-started.md](docs/getting-started.md#sparkwing-cloud).

Pipeline builds satisfy the Go floor declared in `.sparkwing/go.mod` and
its resolved overlay. Sparkwing raises an older fixed `GOTOOLCHAIN` pin for
builds; pipeline steps retain your pin. With `GOTOOLCHAIN=local`, install a
sufficient Go or permit toolchain downloads. `sparkwing doctor` reports the
running Go, floor, pin source, and fix. See
[Go toolchain floor](docs/sparks.md#go-toolchain-floor).

`sparkwing info` surveys the current repo and suggests next commands.
`sparkwing docs list` browses the embedded reference (offline,
version-locked).

## What this module is

The Go module pipeline authors import:

- **[`sparkwing/`](./sparkwing)** -- the stable user-facing DSL: Plan,
  Job, Work, Step, modifiers, runtime helpers (`sparkwing.Bash`,
  `sparkwing.Exec`, etc.), wire types. This is the package with
  stability guarantees.
- **Other `pkg/` packages** -- `pkg/match`,
  `pkg/wingwire` and the rest. Exported
  and covered by the same stability promise as `sparkwing/` (see
  [VERSIONING.md](./VERSIONING.md)), but they are CLI and controller
  plumbing rather than pipeline-authoring API.
- **Everything under `internal/`** -- the controller and its client, store,
  storage backends, orchestrator, admission and similar implementation packages.
  Implementation detail that changes at any time; Go forbids importing
  it from outside this module.

## Authoring pipelines

Executable jobs evaluate `SkipIf` and memo checks on their executing host, inside
their concurrency slot. A skipped job still waits for that slot, then releases
its groups without running its body. See [admission](docs/admission.md).

```go
package jobs

import (
    "context"

    sw "github.com/sparkwing-dev/sparkwing/sparkwing"
)

type Hello struct{ sw.Base }

func (Hello) Plan(ctx context.Context, plan *sw.Plan, _ sw.NoInputs, run sw.RunContext) error {
    sw.Job(plan, run.Pipeline, func(ctx context.Context) error {
        sw.Info(ctx, "hello, sparkwing")
        return nil
    })
    return nil
}

func init() {
    sw.Register[sw.NoInputs]("Hello", func() sw.Pipeline[sw.NoInputs] { return &Hello{} })
}
```

Register the `entrypoint` that `.sparkwing/sparkwing.yaml` names, not the
pipeline name: the scaffold's `name: hello` entry has `entrypoint: Hello`.

`sparkwing pipeline new` scaffolds a working stub. See [`docs/`](./docs)
for the full reference; [`docs/sdk.md`](./docs/sdk.md) is the SDK
flat reference.

For scheduled local work, scaffold `--template scheduled-report`, review and
commit the files, then run `sparkwing schedules install --profile=`. Installation
pins the pipeline and arms its declared cadence through the native timer on
Linux/macOS. Windows installation records schedules but does not fire them
automatically. On Windows, use WSL2 with systemd for supported scheduling.
The machine must be awake for timer-started work.
Inspect it with `sparkwing schedules list --profile=`. See
[`docs/schedules.md`](./docs/schedules.md).

The local controller starts on demand and serves the dashboard while it runs.
`sparkwing dashboard open` prints a one-time sign-in link. On Linux/macOS,
`sparkwing daemon install` installs the controller as a login service.

## Dashboard

The Runs tab filters by status, trigger, repository, pipeline, branch, commit
and tag. Click a trigger badge to include or exclude that source, or use the
Trigger dropdown. Filters stay in the URL across reloads and shared links.

The Crons tab shows recent fires as colored bars. Hover for status and timing,
click a bar to open its run, or expand a schedule to inspect its history and
cadence.

## HTTP API

The controller's HTTP API (served by `sparkwing-controller` in
cluster mode and embedded in the `sparkwing` CLI for laptop mode
behind `sparkwing dashboard open`) is documented as an OpenAPI 3.1
spec at
[`api/openapi.yaml`](./api/openapi.yaml). Every route and its
authorization policy (`x-sparkwing-policy`) is listed there; routes with
a shared wire type also describe their request and response shapes, and
the rest are marked `x-sparkwing-wire: undocumented`.
`bash bin/gen-api-docs.sh` writes the file from the route policy table
(`capability.Routes()`) and the shared wire types, and
`bash bin/check-api-spec.sh` fails when the file and that table
disagree.

To view it: paste the file into [editor.swagger.io](https://editor.swagger.io)
for an interactive renderer, or open with any OpenAPI-aware tool
(Redoc, Stoplight, Postman, etc.). Sparkwing's internal Go client at
[`internal/controller/client/`](./internal/controller/client) implements these
routes. External clients use the HTTP contract described by the spec.

## Stability

Sparkwing follows semantic versioning, but with explicit scope: only
some packages and surfaces carry stability promises. The short version
is that `pkg/...`, the Go and TypeScript author SDK, CLI flags, wire
formats, and YAML configs are covered; everything under `internal/...`
is implementation detail and may change at any time. The author SDK
takes additive changes only. We normally batch changes for Monday, but
we can release any day once checks pass if people are waiting. Before 1.0,
breaking changes require a minor release.

See [VERSIONING.md](./VERSIONING.md) for the full policy, the
removal procedure, the release cadence and the pre-1.0 caveat.
User-visible changes land in [CHANGELOG.md](./CHANGELOG.md); CI
enforces that covered surfaces ship with matching entries.

## Dependencies

- `github.com/fsnotify/fsnotify` lets registry tests observe staging-file creation because filesystem events avoid timing-based polling.
- `k8s.io/utils` supplies fake clocks for chaos tests because advancing time makes settling and process-guard assertions deterministic.
- `golang.org/x/sync` joins concurrent controller and runner image publication and cancels sibling registry work on failure (build tooling).
- `github.com/go-logr/logr` supplies the discard logger that silences OpenTelemetry's internal logging, because its default writes unfiltered output to stderr.

Managed pre-push hooks provide `SPARKWING_GATE_PUSH_REFS` to their local
pipelines. It contains Git's ref updates, so checks can distinguish a branch
push from a push to main. See [hook context](docs/hooks.md#reading-what-is-being-pushed)
and the [environment reference](docs/environment-variables.md).

Hosted PostgreSQL controllers can set `SPARKWING_HOSTED_SLICE_SECONDS` to choose
the [prepaid slice for metered Cloud jobs](docs/billing.md#metering).

## Development candidates

`.xwing-env.yaml` declares an optional Xwing install hook for this repository.
Xwing supplies `XWING_TOOL_SOURCE` and `XWING_TOOL_DEST` as absolute paths.
The hook uses the native installer with a private named destination and preserves
the native version recipe. It reuses the web export only when its recorded inputs
and every output file still match. Go-only edits keep that export. It ignores an
ambient `SKIP_WEB_BUILD` because a candidate must validate the selected assets.
See [frontend export reuse](docs/build-caching.md#native-frontend-exports) for
invalidation and fallback behavior.
Existing destination files are rejected. Xwing owns candidate selection and the
`sparkwing` runtime profile. The hook does not install a host service or replace
the normal executable.

## Support and reporting issues

For Sparkwing Cloud accounts, billing and runs, email support@sparkwing.dev.
[Support](docs/support.md) lists what to include and how quickly to expect a
reply. Open a public issue for bugs and feature requests at
[github.com/sparkwing-dev/sparkwing/issues](https://github.com/sparkwing-dev/sparkwing/issues).
Report suspected vulnerabilities privately by following the
[security policy](./SECURITY.md).

## License

Sparkwing is source-available under the Elastic License 2.0. You can
read, modify, and use it internally for free; you cannot resell it as
a managed service. See [LICENSE](./LICENSE).
