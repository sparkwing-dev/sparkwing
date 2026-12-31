# Dependency caches: `.Cache()`

A node declares the dependency store it needs; sparkwing restores it
before the node runs and saves it after the node's first successful
run. A host whose store already has content, such as a laptop's
`GOMODCACHE`, keeps that content and neither restores nor saves. The
cache pays on a fresh Kubernetes pod: the pod starts with an empty
module cache, and without a dependency cache every run re-downloads
every module through your NAT gateway.

```go
sparkwing.Job(plan, "test", runTests).
    Cache(sparkwing.GoModules())
```

## Run the demo

From the root of a sparkwing checkout, with Go, Git and access to the
Go module proxy:

```
bash examples/dep-cache/demo.sh
```

The script scaffolds a throwaway app (with real third-party deps) and
a one-node pipeline into a temp directory, builds the CLI from the
checkout, then runs `sparkwing run test` twice:

1. **Cold.** The module cache is empty. `go test` downloads modules;
   after the node succeeds the cache is archived and saved:

   ```
   test | go: downloading github.com/google/uuid v1.6.0
   test | go: downloading gopkg.in/yaml.v3 v3.0.1
   test | cache go-modules: miss (key 7755563ffe41); saved 244.3 KiB
   ```

2. **Warm, on a simulated fresh pod.** The script wipes GOMODCACHE the
   way a new runner pod would start, then reruns with `GOPROXY=off`:

   ```
   test | "ok  \texample.com/depcache-demo\t0.229s"
   test | cache go-modules: hit (key 7755563ffe41); restored
   ```

   `GOPROXY=off` makes the proof structural: if the restore hadn't
   worked, the run would fail instead of quietly re-downloading.

The two runs use an isolated `SPARKWING_HOME` and `GOMODCACHE`, and the
script removes both. The CLI build, the pipeline build and `go test`
use your normal Go build cache, and the CLI build also uses your normal
module cache.

## What to declare

- `sparkwing.GoModules()` -- the Go module cache, keyed on `go.sum`.
- `sparkwing.Npm()` -- npm's download cache (not `node_modules`), keyed
  on `package-lock.json`.
- `sparkwing.Dir(path, sparkwing.KeyFromFile("Gemfile.lock"))` -- any
  directory, keyed on any file.

On a laptop the archives live under `$SPARKWING_HOME/data`. Cluster hosts
with an authenticated storage binding use `depcache` records and signed `/data`
transfers. See `docs/caching.md` ("Dependency caches") for key semantics
and what a failed restore or save does.
