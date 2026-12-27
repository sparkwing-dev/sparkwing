# Caching

Job memoization, dependency caches and compiled pipeline binaries have separate
keys. Build tools can also use their own layer caches. Each declaration identifies
content. The host authorizes the storage namespace independently.

## The model

`Memo` reuses a successful job's recorded output and artifacts. It accepts a
built-in input recipe or an author callback returning a JSON value. After
SkipIf permits the job, the executing host evaluates the recipe or callback and
hashes its value under the job's admission permit, before the body runs.

```go
sparkwing.Job(plan, "build", func(context.Context) error { return nil }).
    Memo(inputs.Compose(
        inputs.Files("**/*.go", "go.mod", "go.sum"),
        inputs.Env("GOOS", "GOARCH"),
        inputs.Const("toolchain-v1"),
    ), sparkwing.MemoTTL(7*24*time.Hour))
```

```ts
plan
  .job("build", () => undefined)
  .memo(compose(files("**/*.ts", "package.json", "package-lock.json"), env("NODE_ENV"), constant("toolchain-v1")), {
    ttlMs: 7 * 24 * 60 * 60_000,
  });
```

The `sparkwing/inputs` helpers declare recipes in the plan; TypeScript imports
the same recipes (`files`, `repoFiles`, `ignore`, `tree`, `env`, `parts`,
`constant` and `compose`) from `@sparkwing/sdk`. `Files` selects
tracked files, `RepoFiles` selects all tracked files with optional `Ignore`
patterns, and `Tree` includes every regular file recursively, including untracked
files, while skipping symlinks. Tree roots must be relative paths inside the
checkout. Absolute paths and paths escaping the checkout are refused. Traversal
and reads use scoped filesystem handles that confine access to the checkout.
Concurrent same-inode symlink swaps inside the checkout can go undetected.
Tracked symlinks contribute their target text and entry type. Their target
contents are never read. Missing or unreadable inputs fail on the host.

Tree traversal keeps directory handles open along the current path. Deeply nested
trees can exhaust the host's file-descriptor limit and fail the job. Raise that
limit or narrow the tree input before retrying.

Patterns without a slash match basenames anywhere. A trailing slash matches a
literal directory prefix from the checkout root, so `cache/` excludes
`cache/data` but keeps `nested/cache/data`. Other patterns match full paths,
where `**` spans path segments. These rules are shared by Go and TypeScript
because the host performs all matching.

`Env` reads the effective job environment, including startup and body declarations.
Names use the platform's comparison, including case-insensitive lookup on Windows.
Unset variables differ from empty values. `Parts` declares ordered JSON values.
TypeScript refuses nonfinite numbers and `undefined`, including nested values,
because JSON transport would lose their identity. `Const` declares a nonempty
string, validated by the host. `Compose` combines recipes in order.
TypeScript provides `files`, `repoFiles`, `ignore`, `tree`, `env`, `parts`, `constant` and
`compose` with the same host semantics.

A checkout without a remote repository identity uses a machine-local `local:`
key. Local claims reuse memoized results and dependency caches within that
repository and host scope. Remote-cache and publication profiles cannot read
these records. `--no-memo` executes the job body instead of reusing a memo.

`MemoTTL` accepts at most 30 days. Missing or corrupt cached bytes produce a miss.
Lookup refusals fail the job. Publication requires committed success. A
`--dry-run` run publishes no memo. A `--start-at` or `--stop-at` run publishes
none for a job whose steps it skips; a job that keeps all its steps publishes as
usual.

## Building keys

`MemoKey(parts...)` collects values for host hashing. It performs no hashing in
the SDK. Resolve a typed reference inside a callback when its result is an input:

```go
build := sparkwing.Job(plan, "build", &Build{})
output := sparkwing.RefTo[BuildOutput](build)
sparkwing.Job(plan, "deploy", func(context.Context) error { return nil }).
    Memo(func(ctx context.Context) (sparkwing.MemoValue, error) {
        return sparkwing.MemoKey("deploy", output.Get(ctx).Digest), nil
    })
```

```ts
const build = plan.job("build", () => ({ digest: "sha256:example" }));
plan
  .job("deploy", () => undefined)
  .needs(build)
  .memo(async (ctx) => memoKey("deploy", (await ctx.output(build))?.digest));
```

A TypeScript output read needs a declared edge, so the deploy job also names
`build` in `.needs`.

Choose stable key parts that distinguish different work. Each member of a group
needs its own key when its inputs differ.

## What a cache hit skips

A hit restores the recorded output and artifact references. The host skips the
job's body and execution hooks, then settles it as memoized and releases its
job groups. The job still waits for its concurrency slot. On local
controllers, when machine admission would make a job wait, the CLI host or
the built-in runner on the private controller socket can check the memo
first. Up to four jobs per process can check their memos early. Only one
can prepare to check at a time. If either limit is busy, the job waits for
normal admission. Metered jobs, launcher or
bootstrap awards, jobs with `SkipIf`, and runners using an HTTP controller
connection use normal admission. A miss recomputes the key and checks the
memo again after obtaining the lease.
Burst jobs still check the memo under their lease. Memoized attempts do not
contribute to [CPU burst history](admission.md#cpu-burst-lane). A runner on a
full machine still withdraws new job claims.
Declare file results with
[`Artifacts`](artifacts.md); `Consumes` stages those files for a dependent job.

## Opting out per invocation

Return `sparkwing.NoMemo, nil` (TypeScript `noMemo`) from a key callback to bypass reuse for that job.
`sparkwing run <pipeline> --no-memo` bypasses memoization for the invocation.
Dependency directory caches remain a separate declaration.

## Dependency caches

`Cache` declares directories restored before a job attempt. A successful attempt
can save their contents. A `--dry-run` run saves none, and a `--start-at` or
`--stop-at` run saves none for a job whose steps it skips, because the directory
may be incomplete. Missing caches and failed transfers allow cold execution.

```go
sparkwing.Job(plan, "test", func(ctx context.Context) error {
    _, err := sparkwing.Exec(ctx, "go", "test", "./...").Run()
    return err
}).Cache(sparkwing.GoModules())

sparkwing.Job(plan, "web-test", func(context.Context) error { return nil }).
    Cache(sparkwing.Npm())

sparkwing.Job(plan, "gems", func(context.Context) error { return nil }).
    Cache(sparkwing.Dir("vendor/bundle", sparkwing.KeyFromFile("Gemfile.lock")))
```

```ts
plan
  .job("test", async (ctx) => {
    await ctx.exec(["go", "test", "./..."]).run();
  })
  .cache(goModules());

plan.job("web-test", () => undefined).cache(npm());

plan.job("gems", () => undefined).cache(dir("vendor/bundle", "Gemfile.lock"));
```

### Did the cache work?

Each declared cache writes one line to the job log, and the same text as a job
annotation, when the job's last attempt finishes. `runs status --run <id> -o json`
lists them under `jobs[].annotations`. A line names the cache, adds its directory
when that is a `Dir()` path inside the checkout, and masks the job's secrets. It
never shows a resolved host directory or a path outside the checkout.

| Line | Meaning |
|---|---|
| `hit (key K); restored` | A saved archive for this lockfile restored the directory. |
| `miss (key K); saved N` | Nothing was saved for this lockfile yet; the successful job saved it. |
| `miss (key K); nothing to save, ...` | The directory was still empty after the job, so there is nothing for the next run. Check the path. |
| `miss (key K); not saved because the job did not succeed` | Only successful attempts save. |
| `miss (key K); not saved because this run did not run the whole job` | The run used `--dry-run`, or its `--start-at` or `--stop-at` skipped steps of this job. The next full run saves. |
| `present on this host (key K); not restored or saved` | The directory already had content, so the host neither restored nor saved it. `Npm()` and `GoModules()` usually report this on a developer machine, whose `~/.npm` and `GOMODCACHE` persist between runs. |
| `no key file (F) in the checkout; running uncached` | None of the files the cache keys on exists, so the job ran without the cache. |
| `restore failed (key K); ran cold; ...` | A warning: the saved archive could not be restored, so the job ran cold. The rest of the line says whether it saved. |
| `save failed` / `preparation failed` | A warning; the next run starts cold, or this one ran uncached. |

`K` is the first 12 characters of the cache key, which changes when the lockfile
changes.

### Directory helpers

`GoModules()` uses `go.sum`. `Npm()` uses an npm lockfile. `Dir()` names a
directory and explicit lockfile input. `DirCache.Key(workdir)` hashes the
declaration, platform and lockfile content inside that workspace. An escaping
path, missing input or read failure returns an error.

A `Dir()` path is relative to the workspace. Plan validation refuses an absolute
path or one that leaves the workspace, and the host opens the directory through
the workspace when it restores or saves the cache, so a symlink cannot lead it
outside. `GoModules()` and `Npm()`
on a runner the run's owner does not own use the runner's own `GOMODCACHE` and
npm cache, never values the job declares.

### Storage

Local runs keep dependency-cache records and archives in the local controller,
scoped to the checkout. A remote repository and Git branch are optional. Hosts
restore through their signed data binding and refresh it after execution, so
retries save under the final attempt. A refused binding runs cold or skips saving.
Downloads verify length and SHA-256 and close before extraction publishes files.

Remote cache records use repository-bound authority and signed `/data` transfers.
The read-only cache contract permits verified default-branch memo, artifact and
dependency-cache records. It has no write or pipeline-binary fetch operation.
Attached and detached local runs use the checkout's origin default branch as a
lookup hint. The controller verifies the producing run's default-branch trust.
Local pipeline binaries stay on the machine that builds them.

### Who shares a cache

Memo, dependency-cache, output and pipeline-reference records are written
under the scope of the identity the run was sealed with at intake. A run
started by a signed GitHub App delivery writes under its verified ref when a
launcher pod, Sparkwing Cloud or a GitHub-hosted Actions runner runs it; on a
plain-machine, persistent or self-hosted Actions runner it writes under that host's scope, `manual:host-<id>:<ref>`,
unless the team turned on `high_trust` ([security](security.md)). Every other
run writes under its own scope, `manual:<writer>:<ref>`:

| Run | Writer |
| --- | --- |
| CLI, API or dashboard run, and a schedule's "run now" | The submitting principal, for example `account/<id>` |
| Fire of a schedule a non-admin armed | The member who armed it, `armer/<id>`, shared across that member's schedules |
| Fire of an admin-armed default-branch schedule ([schedules](schedules.md#pause-edit-and-run)) | That schedule, `schedule/<id>` |
| Fire of a locked, overridden or non-default-branch admin-armed schedule, and an App, schedule or Actions run demoted by a branch or tag `source:` pin | That run alone |
| Child not at its parent's exact revision, under an asserted parent | The parent's writer |
| Child not at its parent's exact revision, under any other parent | The parent run, `run/<id>` |
| Run bound to a GitHub Actions push | `actions`, shared per ref |
| Retry in full or failed mode | The source run's writer |

A run whose code Sparkwing fetched from its GitHub repository (a console or CLI
branch run, "run now", an App schedule override, or a branch or tag `source:`
pin) puts `fetched/` before its writer, for example
`manual:fetched/account/<id>:<ref>`. It reads its repository's pipeline secrets
and claims its repository in OIDC, so it never restores what the same member's
uploads, local runs or `publish` wrote, and they never restore what it wrote.

A child at its parent's exact revision, and every retry, write under the scope
of the run they inherit from. Retries preserve the sealed writer, code and
inputs in full and failed modes. The retrier is recorded separately as an actor.
Every run writes only its own scope. A run under a `manual:` writer scope
(a CLI, API, dashboard or local run, or a member-armed schedule's fire) reads
its own scope first, then the same writer's scope on the repository's default
branch, so the first local run on a new branch of a checkout restores the memo
and dependency-cache records that writer's runs of `main` saved in that checkout.
Each local checkout, including each `git worktree`, is its own repository, so a
new worktree still starts cold. The default branch
comes from verified records when intake learned it there, otherwise from the
checkout's `origin/HEAD`, and is spelled like the run's own ref (`main` or
`refs/heads/main`). A run that cannot resolve a default branch reads only its
own scope. Those records stay unverified: the run never writes the default-branch
scope, and verified, Actions and admin-armed schedule runs get no such fallback. Repository-proven runs also
read verified records of the proven repository's default branch, which intake learns
from the verified records already stored, and a verified pull request also
reads verified records of its base branch. One member's manual run therefore
cannot feed memo or cache entries to another member's runs or to scheduled,
Actions or App builds of `main`, and manual runs by different members do not
share a cache. GitHub Actions restores from the current branch, the default
branch and a pull request's base, never a sibling branch; CircleCI shares
caches across a project.

## Pipeline binary cache

Sparkwing compiles the pipeline module and stores the binary under
`$SPARKWING_HOME/cache/pipelines/v1/entries/<key>/` for reuse until its
source inputs change. Compiled pipeline binaries are built on this machine and
stay in its local cache. Explicit publication and remote memo/artifact reads do
not transfer pipeline executables.

`sparkwing cache warm --checkout /path/to/repo` prepares this local cache. A Go
checkout compiles its pipeline. A TypeScript checkout installs dependencies.
When a Go pipeline reuses a compiled binary, the CLI prints
`Cache hit: pipeline binary`, including on the run after a successful warmup.
A run that compiles prints `Cache miss: pipeline binary compiled in <duration>`,
so a cache that a CI provider failed to restore shows up in the run output.
See [Warmup](sparks.md#warmup) for receipts and the process-policy integration.

### The key

The key fingerprints the inputs sparkwing controls: the effective Go version,
including its patch, `GOOS`/`GOARCH`, the `go build` flags sparkwing passes, the
contents of `.sparkwing/`, the contents of every local `replace` target,
the directives of a covering `go.work`, and the resolved module overlays.
Effective `go env` settings, including `GOAMD64`, `GOARM64`, `GOFLAGS`,
`GOTOOLCHAIN`, `GOEXPERIMENT`, `GOFIPS140`, `CGO_ENABLED` and the module verification settings
`GOSUMDB`, `GONOSUMDB`,
`GOINSECURE`, `GOPRIVATE` and `GONOPROXY`, also contribute to the key, so a
binary built with checksum verification relaxed is never reused by a run with it
on. Different build settings produce
different cache entries. `PATH` itself is not part of the key: the `go`, C
compiler and `pkg-config` executables it resolves to are, by resolved path, size
and modification time. Activating a virtualenv or a Node version manager keeps
the compiled pipeline; upgrading Go behind the same `PATH` rebuilds it.

Every file Go could embed is hashed, including directories whose names begin
with `.` or `_`. When a file vanishes or changes while the key is computed, the
key is computed again; inputs that are still changing after three attempts build
without the binary cache and store nothing.

Contents are hashed, not timestamps -- editing a file back to its
previous bytes restores the previous key. Paths are recorded relative
to the module, and local `replace` targets are recorded by module path
rather than by where they sit on disk. Two checkouts of the same commit
therefore compute the same key from different directories and share one
compiled binary, instead of each building their own.

**Files Go compiles or embeds always contribute to the key**, including files
ignored by repository or global Git rules. Sparkwing asks Go for the dependency
file list and checks it twice for changes. The broader module-tree hash excludes
ignored files unless `sparkwing run --hash-all-files` is set. That flag also
hashes ignored files outside the selected build inputs.
Go file overlays contribute their map and replacement contents, including files
that exist only in the overlay, plus the module and workspace metadata Go reads. Automatic `default.pgo` profiles and profiles
selected by `-pgo` contribute their contents even when ignored or outside the checkout.

Builds run with `CGO_ENABLED=0` unless the environment sets `CGO_ENABLED`.
Without cgo an uncached compile skips the C toolchain and the cgo variants
of `runtime`, `net` and `os/user`, 1 to 3 seconds on a two-vCPU CI
runner. A pipeline that imports a package written with cgo sets
`CGO_ENABLED=1` in its environment; the key records the effective value,
so an unset `CGO_ENABLED` and `CGO_ENABLED=0` share a binary.

Builds pass `-trimpath`, which keeps the build directory out of the
binary. That is what lets two checkouts produce byte-identical output;
the cost is that panics report module-relative paths rather than paths
on your machine.

Builds also pass `-ldflags "-s -w"`, which drops the symbol table and
DWARF and takes roughly 30% off the binary and a third off its link
time. Panic tracebacks and `runtime/debug.ReadBuildInfo` survive. A
debugger still attaches, without variable names or line numbers, and a
core dump cannot be symbolised. Pass `sparkwing run --no-bincache` to
run the pipeline from a temporary build with debug symbols when you need
those.

### Bounding the cache

After each new entry, Sparkwing reclaims inactive entries to fit a byte
ceiling and an entry count.

Before editing these settings, follow the [0600 config recipe](machine-config.md#permissions-and-writes).

| [config.yaml](machine-config.md) key | Default | Meaning |
| --- | --- | --- |
| `cache.max_bytes` | `2GiB` | Total size ceiling. Accepts a suffix (`512MiB`, `4GB`). `0` disables. |
| `cache.max_entries` | `20` | Entry count ceiling. `0` disables. |

`sparkwing cache prune --max-bytes` and `--max-entries` override them for
one prune. Writers using a linked shared cache leave automatic pruning to
the cache owner, so private caller settings cannot evict the owner's entries.
A symlink to the state home itself keeps the owner's configured limits.

Pruning scans a bounded set of entries and deletes the oldest candidates first.
A kernel-backed lease spans lookup through process exit; prune skips active
executions and writers.

Prune reports logical bytes removed, measured by file length. It does not
estimate physical space reclaimed. Callers must remeasure filesystem capacity
before admitting more work because concurrent activity can change free space.

Inspect and reclaim on demand:

```bash
sparkwing cache status                      # size, ceilings, recent entries
sparkwing cache status --all-entries -o json        # every entry, machine-readable
sparkwing cache prune                     # trim to the configured ceilings
sparkwing cache prune --max-bytes 512MiB  # trim to a smaller budget
sparkwing cache prune --all-entries               # reclaim everything
```

### Why did it recompile?

`sparkwing cache explain` prints the key, whether it is cached, and every
input behind it with its own digest. It applies the same native Go platform,
workspace isolation, and module-file settings as a pipeline run:

```
INPUTS
  effective Go environment  669365bbd24f  resolved toolchain and build settings
  compiled inputs   a7e9d80dbf03  Go-selected source and embedded files
  platform          8828cb814901  darwin/arm64
  build flags       60dbf03edb4e  -trimpath -ldflags -s -w
  module tree       035b55fe2c64  36 files, 346.1 KiB
  replace example.com/sample/module  e68a991b153a  1439 files, 10.0 MiB (19 gitignored, excluded)
```

Comparing two checkouts input by input shows exactly what differs -- if
`module tree` matches and a replace target does not, the pipeline source
is identical and a dependency is not. The ignored-file count describes the broader
tree hash. Compiled inputs remain
covered by the separate `compiled inputs` digest.

Save `cache explain` output before changing build inputs, then compare it
with the next explanation to see which digests changed.

To skip the binary cache entirely for one invocation, pass
`--no-bincache`; sparkwing builds a temporary binary with debug
symbols, then runs it with your original environment. The Go toolchain floor
adjustment applies only while building.
