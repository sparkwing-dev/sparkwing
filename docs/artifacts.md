# Node artifacts


Artifacts move **files** between nodes. A producer node declares the
files it emits; a consumer node declares which producers it draws from,
and the orchestrator stages those files into the consumer's workspace
before it runs. The transfer is explicit and content-addressed: a
consumer never reaches into another node's working directory, and the
files it receives are an immutable snapshot of what the producer
published.

Use artifacts for files. Use [`Ref[T]`](sdk.md) for data values --- a
number, a struct, a computed string passed as a typed output. The two
are complementary: a node can return a typed `Ref[T]` *and* publish
artifacts in the same run.

## Names and filesystem collisions

Artifact names are stored and returned byte-exactly, with no Unicode
normalization. NFC and NFD spellings are two distinct artifacts: a name
containing precomposed `é` (U+00E9) differs from one containing `e` followed by
U+0301, even when both display alike. Use the exact spelling in `--path`.

A destination filesystem may treat those spellings as the same path. Before renaming a verified
download into place, the CLI checks whether `--dest` exists. An occupied
destination is invalid usage: the command exits 2, names the path and asks for a
distinct `--dest`, leaving the existing file unchanged. The check and rename
are separate; a file created concurrently after that check can be replaced.
Choose distinct destination names, such as `artifact-nfc.txt` and
`artifact-nfd.txt`, to keep both files on such a filesystem. The CLI downloads
one file at a time; it does not extract archives. Extraction by another tool
follows that tool's collision policy.

Pipeline `Consumes` staging replaces destination paths. If distinct artifact
names resolve to one filesystem path, the later staged file can replace the
earlier one. Use names that remain distinct on every consumer filesystem;
separate producers can also use separate `Into` prefixes.

## Inspect and download

List the files a run committed, or select one job:

```sh
sparkwing runs artifacts --run 42
sparkwing runs artifacts --run 42 --job build --limit 20 -o json
sparkwing runs artifacts --run 42 --job build --path dist/app.tar.gz --dest app.tar.gz
```

Add `--profile NAME` for a remote controller. JSON emits one object per file
with `run_id`, `job_id`, `path`, `digest` (SHA-256), `size` (bytes), and `mode`,
followed by a `kind: "page"` record with `returned`, `limit`, `truncated`, and
`next_cursor` when more files exist. Listings default to 40 files in job and
path order. Set a positive `--limit` and pass `--cursor` the previous
`next_cursor` with the same run and job filters to continue. An empty listing
still emits its page record. Plain output prints one manifest path per line
and sends continuation guidance to stderr. Text listings quote paths
containing control characters. A download prints a receipt
with `saved_to` in JSON, or its destination in plain output.

Downloads select an exact path from the job's committed manifest, verify its
size and digest, and refuse an existing destination. Downloads stay in a temporary
file created exclusively beside the destination until verification succeeds,
then check that the destination is absent and rename the verified file into place.
Ctrl-C cancels the transfer and removes the temporary file.
The destination's parent must exist. An unfinished job or an absent or expired
manifest lists no files.
A missing or corrupt retained manifest fails listing. Missing or corrupt file
bytes fail download. Each request checks current team membership with
`runs.read`. Execution claims and cache-only credentials
cannot use this command. Local runs read their local controller's blob store.
Artifact contents are not secret-masked and are readable by any team member
with `runs.read`, as with GitHub Actions artifacts.
Signed storage URLs stay inside the download client. Transfer failures expose
no storage credentials. `--limit` and `--cursor` apply only to listings.

Artifacts carry files. To read typed job values inside a pipeline, use `Ref[T]`.


## The model

A producer declares its output files by glob with `Artifacts`, relative to
its working directory:

```go
build := sparkwing.Job(plan, "build", func(ctx context.Context) error {
    return nil
}).Artifacts("dist/**")
```

```ts
const build = plan
  .job("build", async (ctx) => {
    await ctx.exec(["npm", "run", "build"]).run();
  })
  .artifacts("dist/**");
```

A consumer declares `Consumes(producer)`. That stages the producer's
published files into the consumer's workspace before it runs, and
implies `Needs(producer)` so the producer is ordered first:

```go
sparkwing.Job(plan, "deploy", func(ctx context.Context) error {
    return nil
}).Consumes(build)
```

```ts
const build = plan.job("build", () => undefined).artifacts("dist/**");
plan
  .job("deploy", async (ctx) => {
    await ctx.exec(["./scripts/deploy.sh", "dist"]).run();
  })
  .consumes(build);
```

By default staged files land at the paths the producer declared them
under (`dist/...`). Pass `Into` to relocate the whole set under a prefix
with the producer's internal structure preserved:

```go
sparkwing.Job(plan, "archive", func(ctx context.Context) error {
    return nil
}).Consumes(build, sparkwing.Into("artifacts/build"))
```

```ts
const build = plan.job("build", () => undefined).artifacts("dist/**");
plan.job("archive", () => undefined).consumes(build, { into: "artifacts/build" });
```

`Into` applies to the whole producer; per-file remapping is intentionally
absent, since it would couple the consumer to the producer's filenames.

Consuming a producer that declared no `Artifacts` is a plan-time error ---
there is nothing to stage, so the edge is a mistake the plan rejects up
front rather than a silent no-op. When one consumer draws two producers
whose staged paths overlap, the plan emits a lint warning and the
last-staged producer wins at that path.

Both modifiers exist at group scope too: `JobGroup.Artifacts` declares the
same globs on every member, and `JobGroup.Consumes` stages a producer
into every member's workspace. See the
[SDK reference](sdk-reference.md) for the full signatures.

## Always publish, always stage

Publishing and staging are independent of memoization. A node that
declares `Artifacts` publishes its files every run, whether or not it also
declares [`.Memo()`](caching.md). A consumer stages its declared
artifacts every time it runs.

A producer that promises outputs it cannot deliver fails: if a declared
file is unreadable when the orchestrator captures it, the node fails
rather than publishing a partial set. A glob that legitimately matches
nothing records an empty set instead --- some outputs are optional, and
absence is not failure.

Capture stays inside the workspace by path: it resolves each match's
symlinks and compares the target against the workspace root. A path a
glob names literally fails the node when it resolves outside; a path a
wildcard swept up, and any target that resolves to a directory outside
the workspace, is skipped with a warning instead, since the pipeline
never promised that file. The check reads paths, so it sees symlinks
only: a hard link planted in the workspace still publishes the file it
points at if the runner can read it.

## Immutable, content-addressed edges

Each published file is stored under the digest of its own bytes, so
identical files across runs and producers store once. A producer's
published set is described by a manifest --- the list of relative paths
and their content digests --- stored under the manifest's own digest.
The producer node records that one digest.

A consumer stages by reading the producer's recorded manifest digest,
fetching the manifest, and writing each file's bytes at the recorded
path with the recorded permissions. Because the edge is the digest, the
files a consumer receives are exactly the bytes the producer published;
they cannot drift between publish and stage.

This is what lets caching and artifacts compose. A
[cache hit](caching.md) replays a producer's typed output without
re-running it, and carries the producer's artifact manifest forward
unchanged --- so a downstream `Consumes` stages the same files whether
the producer ran or hit. Caching a file-producing node is supported:
pair `.Memo()` with `Artifacts`.

## Both execution modes

Local runs store artifacts in their local blob store. Explicit
`--cache-from PROFILE` access reads authorized remote records without writing
them. Staging checks blob and manifest
digests and fails when cached bytes are missing or corrupt. A memo entry, or a
coalesce leader, without a required artifact manifest, or whose manifest or
any file it lists is gone from the store, is a miss and rebuilds the producer.

Artifacts flow the same way wherever a node runs. In a local run each
node process captures and stages against its working directory, which
is the machine's own filesystem, so a producer and a consumer on the
same machine still exchange files through the store rather than by
leaving them where the next node happens to look. In distributed
execution each node runs in its own worker pod with a fresh workspace;
the worker resolves the shared artifact store and stages the producer's
files into the pod before the body runs, then publishes the node's
outputs back to the store on success. The producer and consumer never
share a filesystem --- the store is the only channel --- which is why
the edge has to be content-addressed rather than a path handoff.

Local jobs may see each other's files when they run in the same checkout.
A local run submitted with `--ref` on one controller shares its writable
committed checkout across job claims. The pipeline definition has a separate
checkout. A run submitted from a working tree can need a private checkout of
the accepted revision if the original tree advances. Jobs placed on different
machines have separate filesystems. Declare `Artifacts` and `Consumes` for
files that later jobs need in every placement.

## Non-goals

- **Passing data, not files.** A node's computed value --- a version
  string, a count, a struct --- travels as a typed [`Ref[T]`](sdk.md),
  not as an artifact. Artifacts carry files; `Ref[T]` carries data.
- **A shared mutable scratch tree.** Artifacts are immutable snapshots
  handed from one node to another, not a working directory several nodes
  read and write in place. When steps need a shared mutable tree, keep
  them as steps within one job --- a job's steps share one workspace.
- **Reaching into another node's directory.** A consumer receives only
  what a producer declared with `Artifacts`, staged through the store.
  There is no path by which a node reads another running node's
  workspace.
