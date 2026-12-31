# CHANGELOG style

The rubric the pre-release manicuring agent applies to `CHANGELOG.md`
and the migration guides under `docs/migrations/`. Manual edits should
follow the same conventions so the agent's diff at release time is
small.

Pairs with [VERSIONING.md](VERSIONING.md) (the stability policy)
and the release pipeline in `.sparkwing/jobs/release.go` (which
auto-renames `## [Unreleased]` to `## [vX.Y.Z] - YYYY-MM-DD` on tag).

## Authoring fragments

Add a unique `docs/changes/<slug>.md` for each change. Start with a category
heading and use the bullet shape below. A fragment may contain several categories.
Add breaking-change prose as `docs/migrations/unreleased/<slug>.md`, starting
with an H2. Link to `docs/migrations/_unreleased.md#<anchor>` because the CLI
and release checks compose the fragments into that topic.

Run `bash bin/sync-docs.sh` and commit each fragment with its matching mirror.
Keep `[Unreleased]` in `CHANGELOG.md` empty and keep the migration placeholder.
The release pipeline collects fragments in filename order, groups changelog
categories, writes the released notes and consumes source and mirror fragments.
The changelog gate accepts that release diff when it deletes fragments and adds
a versioned section with entries. Later covered changes still need a fragment.
Concurrent changes then add different files. Edits to the same note still need
normal conflict resolution. `CONTRIBUTING.md` rows use union merge; review
concurrent edits to the same rule for duplicate or contradictory rows.

## CHANGELOG.md structure

One `## [Unreleased]` heading at the top, then released versions
descending below. Within each version, **exactly one block per
category** -- never duplicate sub-headings.

Categories (in this order when present):

- `### Added` -- new functionality
- `### Changed` -- existing functionality that behaves differently
- `### Fixed` -- bug fixes
- `### Removed` -- functionality deleted outright
- `### Security` -- vulnerability fixes / hardening
- `### Docs` -- user-facing documentation changes (README, embedded
  docs, examples). Internal-only design docs don't get an entry.

`### Deprecated` is omitted intentionally: sparkwing is pre-1.0 and
follows hard-cut semantics (see VERSIONING.md). Removals go straight
into `### Removed` with a (Breaking) marker.

## Entry shape

Every bullet starts with a bold scope prefix followed by a short
title-line, then optional prose:

```markdown
- **<scope>:** Title-line sentence (no trailing period on the title).
  Optional follow-up prose, migration table, etc.
```

Scope is freeform -- pick the smallest accurate label. Common
scopes:

- `sdk` -- the `sparkwing/` package (author-facing API)
- `cli` -- `cmd/sparkwing/` user surface
- `orchestrator` -- internal dispatch engine
- `controller` / `runner` / `cache` / `logs` / `web` -- per-binary
- `release` -- the release pipeline + CHANGELOG/migration tooling
- `docs` -- documentation-only changes
- `deps` -- dependency bumps

Multiple scopes are fine when an entry truly spans two: `**sdk +
cli:**`. If an entry needs more than two scopes, it probably needs
to be split.

## Breaking changes

Mark inline with `(Breaking)` directly after the scope:

```markdown
### Changed

- **sdk (Breaking):** `Needs(...any)` replaced with `Needs(...Dep)`.
  See [migration guide](docs/migrations/v0.4.0.md#typed-dep-interface) for
  the multi-step pattern. Summary: typed Plan-layer dependency wiring;
  by-name string references no longer accepted.
```

The marker sits **inside** the bold scope: `- **sdk (Breaking):**`, not
`- **sdk:** (Breaking)`. Only the first shape is recognized, so an entry
written the other way is invisible to every check below -- including the
one that requires a migration guide to exist.

An SDK `(Breaking)` entry (scope `sdk` or `typescript`) must link a migration
guide section, and the release cut requires the same of an entry that declares a
wire-format cut. Until paid launch any other `(Breaking)` entry may carry no
link. Every link an entry carries must resolve: write that section in `docs/migrations/unreleased/<slug>.md` and link
the entry to its anchor there; the release pipeline rolls the file to
`vX.Y.Z.md` and repoints the link.

## Migration guides

One file per release that contains a breaking change:
`docs/migrations/v<X.Y.Z>.md`. Target version in
the filename; the "from" version is always the prior release. Adopters
jumping multiple versions read the files in chronological order.

`docs/migrations/unreleased/*.md` holds the sections the next release owes.
The release pipeline collects them, retitles the guide, writes `v<X.Y.Z>.md`,
resets the placeholder and adds the index row with the changelog commit.
A release with no breaking changes has no guide file.

### File shape

```markdown
# Migrating to v0.4.0

One-paragraph summary of what changed at a glance. Whether the
migration is mostly mechanical, whether ordering matters, total
time estimate if non-trivial.

## Typed Dep interface

Anchor matches the link from the CHANGELOG entry. One H2 per breaking
change. Inside each H2:

- **Before:** code snippet showing the old shape
- **After:** code snippet showing the new shape
- **Why:** the motivation (one paragraph, optional)
- **Edge cases / gotchas:** anything the inline CHANGELOG table can't
  fit (multi-step ordering, deprecated patterns, sibling repos affected)

## CacheOptions rename

(next breaking change)
```

H2 anchors are how the CHANGELOG entry links into a specific
migration. Stable anchor slugs matter; rename with care.

### Index

`docs/migrations/README.md` is an append-only chronological index. The
release pipeline adds the row when it rolls the guide, dated with the
changelog section's own date and summarized from the first sentence of
each `(Breaking)` entry. Tighten that summary by hand afterwards if it
reads long.

## What the linter enforces vs what the agent does

Two layers, with deliberately separate concerns:

- **`sparkwing run lint`** (the CHANGELOG-style gate in
  `.sparkwing/jobs/changelog_lint.go`) catches the mechanical
  violations: duplicate `### Category` sub-headings inside a single
  version section, broken migration-guide links on `(Breaking)` entries
  (file must exist, anchor must resolve to a heading in the file, outside
  a code block, version in the link path must match the section's version), and, at release time,
  an undescribed runs-store schema change: when the embedded schema
  version differs from the previous release, the section being cut -- or
  `[Unreleased]` before the rename -- needs a `(Breaking)` entry naming
  the schema (`unmarked-schema-break`), and every local link target in
  `[Unreleased]`, where the fragments land, must exist from the repository
  root (`relative-unreleased-link`). Output shape:
  `CHANGELOG.md:<line>: <category>: <message>`, one issue per violation,
  exit non-zero with a final `<N> issue(s)` summary. Always-on; no
  env-var gate.
- **The pre-release manicuring agent** does the judgment work: tightening
  prose, choosing scope prefixes, deciding which entries to merge,
  writing the migration-guide bodies into
  `docs/migrations/unreleased/<slug>.md`, pulling internal-cleanup entries
  that don't belong in adopter-facing notes. The linter surfaces
  *what's wrong*; the agent decides *how to fix it*; the release
  pipeline does the mechanical rename, index row and link repointing.

## Runs-store schema changes

The store has one baseline schema, `internal/store/schema.sql`, translated for
SQLite and PostgreSQL. When you change it, bump `expectedSchemaVersion` in
`internal/store/store.go` and add a step to `schemaUpgrades` in
`internal/store/schema_upgrade.go` from the previous version and its baseline
digest. A starting controller applies the steps in order, in one transaction,
after copying a SQLite store to `<store>.schema-<N>-<time>.bak`; PostgreSQL
stores are not copied. It refuses a store whose version has no step or whose
recorded digest differs, and leaves it unchanged. An older binary refuses the
upgraded store, so the change needs a `(Breaking)` entry naming the schema.
`TestSchemaDocumentationNamesBaseline` also requires the changelog to contain
`schema baseline advances to version <N>` and a migration guide to contain
`Upgrade the store in place to schema baseline <N>` or `Recreate the store for
schema baseline <N>`.
The release refuses a tag whose baseline SQL differs from the previous
release's while the version stays the same.

Store compatibility guarantees begin at paid launch, when the baseline restarts
as version 1. Until then the upgrade steps above are the only path between
schema versions. This is separate from the `v1.0.0` API promise in
[VERSIONING.md](VERSIONING.md).

## Pre-release manicuring (what the agent does)

Before cutting `vX.Y.Z`, the agent applies this rubric to the fragments in
`docs/changes/` and `docs/migrations/unreleased/`:

1. **Add scope prefixes.** Every bullet gets `**<scope>:**`. Existing
   prose stays; only the prefix is added.
2. **Surface breaking changes.** Every breaking entry gets the
   `(Breaking)` marker inline after the scope.
3. **Check the migration guide.** Each link a breaking entry carries
   needs its H2 in a `docs/migrations/unreleased/` fragment. The release
   pipeline rolls the guide and the index; it refuses to tag when a link
   names no section, because the prose is yours to write.
4. **Optional polish.** Tighten prose; merge near-duplicate entries
   (e.g., two `### Added` fragments for related work); pull pure
   internal-cleanup entries that don't belong (those are dev-facing,
   not adopter-facing).

The release pipeline (`sparkwing run release -- --version vX.Y.Z`) then takes
over: validates `[vX.Y.Z]` doesn't exist yet, renames `[Unreleased]` to
`[vX.Y.Z] - YYYY-MM-DD`, rolls `docs/migrations/_unreleased.md` to `vX.Y.Z.md`
with its index row and repoints the section's `(Breaking)` links at it, commits
all of that as one release commit, tags it, pushes a merge of it into `main`
with the tag, and GH Actions extracts the section as the GitHub Release body.
`--dry-run` prints what it would rename, repoint and index without writing
anything.

The hosted workflow does not run the release checks. Before pushing a tag by
hand, run `sparkwing run release-verify -- --version vX.Y.Z` on its source.

## Unreleased links

Fragments use the same entry shape as a released section. A breaking entry
links to `docs/migrations/_unreleased.md#<anchor>`. The linter resolves anchors
against the collected migration fragments and the release repoints each link
to the rolled guide. Until paid launch a breaking entry may carry no
link unless it covers the SDK or declares a wire-format cut.

The release copies each fragment verbatim into the root `CHANGELOG.md`, so
write every local link as a repository path such as `docs/caching.md`, never
`../` or `./`. The linter refuses a local target in `[Unreleased]` that does
not exist from the repository root.
