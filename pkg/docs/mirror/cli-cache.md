<!-- GENERATED from the CLI command registry by `sparkwing commands --format markdown --output plain`. Do not edit by hand; regenerate with `bash bin/gen-cli-docs.sh`. -->
<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->
# CLI reference: sparkwing cache

Every `sparkwing cache` command, flag, and argument, generated from the CLI's own command registry. All command groups are indexed in [cli-reference.md](cli-reference.md).

## `sparkwing cache`

Inspect or trim old pipeline binaries and downloaded docs

Inspect and delete compiled pipeline binaries that earlier releases left on this machine.

### Subcommands

- `status` -- Print cache dir, size, ceilings, and recent entries
- `prune` -- Prune the oldest binaries down to the ceilings
- `warm` -- Prepare the local dependencies

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

### Examples

```sh
# Show old pipeline binaries
sparkwing cache status
```

## `sparkwing cache prune`

Prune the oldest binaries down to the ceilings

Remove unused pipeline binaries that earlier releases left, down to the configured limits. Use --docs to clear downloaded documentation instead.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--max-bytes SIZE` | Remove least recently used entries until old pipeline binaries total at most this size, overriding the configured ceiling; zero means no size limit. |
| `--max-entries N` | Remove least recently used entries until at most this many old pipeline binaries remain, overriding the configured ceiling; zero means no entry limit. |
| `--all-entries` | Remove every old pipeline binary that is not in use, ignoring the size and entry ceilings. |
| `--docs` | Clear the downloaded web docs cache instead of removing old pipeline binaries; the size and entry flags are ignored. |

### Examples

```sh
# Prune old binaries to the configured limits
sparkwing cache prune
```

## `sparkwing cache status`

Print cache dir, size, ceilings, and recent entries

Show the size, limits and most recent of the pipeline binaries earlier releases left. Use --docs to inspect the downloaded docs cache.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--all-entries` | List every managed cache entry instead of the 10 most recently used. |
| `--docs` | Report on the downloaded web docs cache instead of old pipeline binaries; other flags are ignored. |

### Examples

```sh
# Inspect old pipeline binaries
sparkwing cache status
```

## `sparkwing cache warm`

Prepare the local dependencies

Prepare this repository's pipelines for a later run by compiling Go source or installing TypeScript dependencies.

Build Go pipelines or install TypeScript dependencies. JSON emits one preparation receipt; plain emits the prepared path.

Go preparation uses the filtered install environment and masks compiler diagnostics.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--clear-cache` | Remove every unused old pipeline binary on this machine before building. |

### Examples

```sh
# Prepare this repository's pipelines
sparkwing cache warm
```
