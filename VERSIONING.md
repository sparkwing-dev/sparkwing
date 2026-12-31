# Versioning Policy

Sparkwing follows semantic versioning with explicit scope: only certain parts of the codebase carry stability promises. This document defines what is covered, what is not, and how breaking changes are announced.

## What's covered

| Scope | Promise |
|---|---|
| `pkg/...` packages | Public API. Breaking changes only in major version bumps (or minor while pre-1.0). |
| Author SDK: Go `sparkwing/` and `sparkwing/{git,docker,services,inputs,cleanup}`, TypeScript `@sparkwing/sdk` | Additive changes only. See [SDK compatibility](#sdk-compatibility). |
| CLI flags (`sparkwing` and subcommands) | Public surface. Renames or removals follow the removal procedure below. |
| Wire protocols (HTTP API request/response shapes, persisted JSON record shapes) | Treated as public API. JSON field renames or type changes are breaking. |
| YAML config formats (`.sparkwing/sparkwing.yaml`, `~/.config/sparkwing/config.yaml`) | Public surface. Field renames or removals are breaking. |

## What's NOT covered

| Scope | Status |
|---|---|
| `internal/...` packages, including `internal/store`, `internal/controller`, its client and cipher tests, and `internal/storage` | Implementation detail. Can change anytime, even in patch releases. External consumers cannot import these (Go-enforced). Wire JSON remains covered regardless of its Go package. |
| `cmd/...` binary internals | The CLI flag surface is covered (above), but the internals of how each binary is built are not. |
| Go `sparkwing/runtime`, `sparkwing/protocol/...` and `sparkwing/testsupport/...` | The Sparkwing host's side of the SDK. Importable only because the host needs them across the module boundary. Pipeline code should not import them. They change whenever the host does. |
| Test fixtures, test helpers, `_test.go` files | Not part of the API surface. |
| Embedded documentation, examples, scaffold templates | May be revised at any time. |

## SDK compatibility

The author SDK is the code a pipeline imports:

- Go: the top-level package `github.com/sparkwing-dev/sparkwing/sparkwing` and its
  `git`, `docker`, `services`, `inputs` and `cleanup` packages.
- TypeScript: `@sparkwing/sdk`, as declared in its `index.d.ts`.

Changes to these surfaces are additive only: new functions, types, methods,
options and optional fields. Pipeline code that builds and plans against one SDK
release builds and plans against every later one.

If a break cannot be avoided, it ships with two things:

- a migration guide section in `docs/migrations/v<X.Y.Z>.md`, linked from its
  `(Breaking)` changelog entry;
- a scripted path in `sparkwing pipeline upgrade` that makes the change for you,
  so moving the pin is one command, not a hand edit.

A break never ships without both, with one exception: a public name may be
removed without the scripted path when a search of this repository, public code
and the maintainers' own pipelines finds no caller. Its `(Breaking)` entry says
that these searches were made and found none.

The changelog lint and the release cut refuse an SDK `(Breaking)` entry (scope
`sdk` or `typescript`) that does not link a section of the migration guide.
Before cutting a release that carries one, unless the entry says that those
searches found no caller, the release owner runs `sparkwing pipeline upgrade` on
a pipeline pinned to the previous SDK and confirms the command makes the change.

Not covered: `sparkwing/runtime`, `sparkwing/protocol/...` and
`sparkwing/testsupport/...`. They are the host's side of the SDK and change
with it.

## Release cadence

- We normally batch changes for Monday's release from `main`. When people
  are waiting for a change, we can release it any day once checks pass.
- Before 1.0, breaking changes require a minor release (`v0.Y.0`). The
  release notes mark each one `(Breaking)` and link its migration guide section, if it has one.
  The release pipeline rejects a patch release (`v0.Y.Z`) that contains a
  `(Breaking)` entry.
- An SDK pin stays runnable. Each new run resolves the newest permitted engine
  that accepts the pin's SDK, so a later run of an unchanged pin can use a newer
  engine; a run already accepted keeps its exact engine through retries and
  resumes. Each engine release is supported for twelve months after
  publication, so a pin you leave alone keeps resolving a supported engine for
  at least twelve months after the newest engine that accepts it was published,
  unless a security problem revokes a release or raises the minimum version.
- Release notes are the
  [GitHub releases](https://github.com/sparkwing-dev/sparkwing/releases); watch
  the repository's releases to be notified. Migration guides are at
  <https://sparkwing.dev/docs/migration-guide/> and in `sparkwing docs migrations`.

## What's a breaking change

Any of the following on covered surfaces:

- Removing or renaming an exported symbol (type, function, method, constant, variable, field)
- Changing the signature of an exported function or method (adding required params, changing return types)
- Adding a method to an exported interface (forces existing implementations to update)
- Changing JSON field names or types in wire-format structs
- Renaming or removing a CLI flag
- Changing CLI flag behavior in a way callers cannot reasonably handle (e.g., changing the default value)
- Removing or renaming a YAML field that consumers write
- Renaming or removing a binary

## Removal procedure

Before 1.0, a covered symbol is removed in the minor release that replaces it (see [Release cadence](#release-cadence)). The author SDK takes no removals except under [SDK compatibility](#sdk-compatibility). The removal ships as a `### Removed` (or `### Changed`) CHANGELOG entry carrying a `(Breaking)` marker inside the bold scope, linked to an H2 in `docs/migrations/v<X.Y.Z>.md` with before/after code when the change has a guide section (see [Migration help](#migration-help)). Where the removed spelling can still be typed -- a retired CLI flag, a retired config file -- the release that removes it recognizes the old spelling and fails with an error naming the replacement, and the migration guide where one exists, rather than accepting it with a warning. That recognition is a reading aid, not a deprecation window: the symbol is already gone, and the recognition is itself removable, after which the old spelling reads as unknown.

## Pre-1.0 caveat

While Sparkwing is at `v0.x.y`, minor bumps may contain breaking changes per Go semver convention; patch bumps never do. Once Sparkwing reaches `v1.0.0`, breaking changes will be confined to major bumps.

## Security support

Only the latest published release receives security fixes. Report suspected
vulnerabilities privately through the process in [SECURITY.md](./SECURITY.md).

## Release process

- Every user-visible change requires a unique `docs/changes/<slug>.md` fragment. The CLI and checks collect fragments into `[Unreleased]`.
- Sections follow [Keep a Changelog](https://keepachangelog.com/): `Added`, `Changed`, `Fixed`, `Removed`, `Security`, `Docs`. (`Deprecated` is omitted -- sparkwing is pre-1.0 and follows hard-cut semantics; removals go straight into `Removed` with a `(Breaking)` marker.)
- Entry format: bold scope prefix, `(Breaking)` inline for breaks, link to the migration guide section where there is one. See [CHANGELOG-STYLE.md](./CHANGELOG-STYLE.md) for the rubric the pre-release manicuring agent applies.
- Every SDK break, wire-format cut and store schema baseline bump in a release gets a corresponding H2 in `docs/migrations/v<X.Y.Z>.md`; releases with no breaking changes have no guide file.
- CI requires a changelog fragment for changes to `pkg/`, `sparkwing/`, or any `cmd/<binary>/*.go`. It also covers chart `values.yaml`, `values.schema.json`, templates, `Chart.yaml`, `Chart.lock`, and vendored `.tgz` dependencies. Tests and testdata are exempt. Other internal files, chart documentation, `docs/`, `examples/`, `web/`, `install/`, and `build/` remain exempt from this file-based check. User-visible changes outside these paths still require an entry under the policy above. The gate lives in `bin/check-changelog.sh` and runs as part of `sparkwing run lint`.
- The chart source/archive check (`go test ./charts -run TestVendoredRunnerBundleMatchesItsSource`) compares runner-bundle values and templates with the vendored archive and checks its filename and lock version against the source version. After a chart change, update the chart version and dependency pin as needed, then run `helm dependency update ./charts/sparkwing-full` and commit the archive and lock together.
- `pkg/docs/changelog.md` is a byte-identical copy of `CHANGELOG.md`, written by `bin/sync-docs.sh` and checked by `bin/sync-docs.sh --check`. It is committed because `go:embed` reads only the package's own directory, so a fresh clone and the module proxy both need the file present to build. Fragment mirrors live under `pkg/docs/mirror/changes/` and `pkg/docs/mirror/migrations/unreleased/`. Normal authoring adds separate files and keeps the shared aggregates empty.
- The release pipeline (`sparkwing run release -- --version vX.Y.Z`) collects the changelog and migration fragments, writes `[vX.Y.Z] - YYYY-MM-DD`, repoints migration links, and stages deletion of consumed source and mirror fragments. It commits after the release gates pass, before tagging. The publication workflow extracts that versioned section as the GitHub Release body, with the annotated tag message and then a changelog pointer as fallbacks.

## Wire protocol

Until live-mode Stripe is enabled, changes use hard cuts. Remove obsolete code,
tests and documentation together and update callers. Do not retain aliases,
forwarding shims, old-peer negotiation or historical compatibility matrices.
Upgrade clients, runners and controllers together when their contracts change.
Persistent configured data and billing records need their own preservation plan.

The controller's HTTP API has a formal contract at
[`api/openapi.yaml`](./api/openapi.yaml) (OpenAPI 3.1). Wire-protocol
changes follow the same semver discipline as Go API changes:

- Renaming a JSON field, removing a field, or changing a field's
  type is a **breaking change**. The removal procedure above
  applies -- announce in a `Changed` / `Removed` CHANGELOG entry
  with a `(Breaking)` marker and a migration-guide link.
- Adding a new optional field, adding a new route, or adding a new
  status code is **non-breaking** when existing callers ignore it.
- Changing a route's path, HTTP method, or required-vs-optional
  status on a field is breaking.

The OpenAPI spec is the source of truth for what the controller
serves; if reality and the spec diverge, the spec is wrong (fix
it). `bin/check-api-spec.sh` regenerates it from the route policy
and shared wire types and fails when the committed file differs;
the `pre-push` and `gate` pipelines run it. The snapshot gate
below covers the Go surface only.

### Local admission daemon

The local controller serves one admission contract. Clients and the controller
must use the matching contract and wire build. An incompatible client receives
an actionable refusal. Upgrades do not negotiate an older contract.

## API surface snapshot

A deterministic text snapshot of the entire covered public API
lives under `.apidiff/`, one file per package
(`pkg_wingwire.txt`, `sparkwing.txt`, …). The snapshot is the
machine-readable source of truth for what the API looks like at HEAD;
godoc comments are deliberately excluded so the file diff captures
only contract-affecting changes.

The lint pipeline (`sparkwing run lint`) regenerates the snapshots
into a tempdir and diffs against the checked-in tree.
**PRs that change the public surface without updating `.apidiff/`
fail CI** -- the snapshot must be regenerated and committed in the
same PR.

Workflow when you change a covered API:

1. Make the source change.
2. Run `bash bin/regen-api-snapshot.sh`.
3. Review the resulting `.apidiff/` diff -- that's the surface change
   reviewers will see.
4. Add a unique `docs/changes/<slug>.md` fragment (Added / Changed /
   Removed).
5. Commit both the source and the snapshot in the same PR.

Snapshot diffs are the single most useful artifact in API-affecting
review: a reviewer scanning the PR sees exactly which exported
symbols moved, in what direction, with no other noise.

## Internal conformance suites

Controller cipher tests live in `internal/controller/ciphertest`.
Tagged log sink and committed reader tests live in `internal/storage/logseg`.
These packages test implementation contracts and carry no public Go API promise.
External callers use the documented HTTP API, the author SDK and public wire
packages such as `pkg/wingwire`. Moving an implementation type does not
change its JSON contract.

## Migration help

When a breaking change ships:

- The CHANGELOG entry includes the scope, a `(Breaking)` marker, the symbol/flag/field being removed or renamed, and, when it has a guide section, a link to it in `docs/migrations/v<X.Y.Z>.md`.
- The migration guide carries the longer-form before/after code, multi-step ordering, gotchas, and any sibling-repo impact. Adopters scanning the release page see the short summary; adopters actively migrating click through to the detailed steps.
- A release containing a breaking change ships `docs/migrations/v<X.Y.Z>.md`, and every `(Breaking)` CHANGELOG entry for an SDK break or wire-format cut links to an H2 inside it. A store schema baseline bump also has an H2 there; other breaks may omit one. `https://sparkwing.dev/docs/migration-guide/v<X.Y.Z>` resolves for the releases that need it. A release with no breaking changes has no guide file.

Full format conventions live in [CHANGELOG-STYLE.md](./CHANGELOG-STYLE.md).
