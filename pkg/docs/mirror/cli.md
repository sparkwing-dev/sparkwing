# CLI Reference

Sparkwing ships a single `sparkwing` binary. This page is a map of what
each command group is *for*; the complete, auto-generated listing of
every command, flag, and argument lives in
[cli-reference.md](cli-reference.md), one `cli-<group>.md` page per
command group (offline: `sparkwing docs read --topic cli-reference`,
or `--topic cli-<group>` for one group). Treat that generated
reference as authoritative -- when this page and it disagree, it wins.

The CLI inspects pipelines and uses controller APIs for state and admission.
The shared host executes SDK processes. See [Headless hosts](#headless-hosts).

## Output

Commands with `--output` use `pretty` on stdout terminals and compact JSON
when stdout is redirected. `--output pretty|json|plain` (or `-o`) overrides
the default. JSON reports occupy one line; JSON lists emit one object per
line, with an empty stream for no results. Errors go to stderr.

Human-readable fields quote C0/C1 controls, DEL and bidirectional formatting
characters as visible escapes. Truncated summaries keep complete UTF-8 runes
within their byte limit. Pipeline completion hints and documentation listing
titles and summaries use the same escaping and rune-safe limits. JSON records
retain the original field values.
Run statistics, schedule and repository metadata, and attributed log searches
also escape their fields in plain mode.
Use `runs logs -o plain` for the original log text, including terminal controls.
Interactive debug sessions and compiler/install diagnostic streams retain their
terminal behavior.

Repository registration uses `repos add --checkout PATH` and
`repos delete --checkout PATH`. Their JSON receipts include the action,
absolute path and affected count. `version hold` and
`pipeline sparks lint|update` also honor the selected output format.

Help, documentation, onboarding cards and completion scripts emit records
with `kind` and `text` in JSON mode. Help also carries command metadata.
Use explicit plain output when consuming their original text:

```sh
source <(sparkwing completion --shell zsh --output plain)
sparkwing docs read --topic pipelines --output plain | less
sparkwing info --for-agent --output plain
sparkwing commands --format markdown --output plain
```

`commands --format markdown --split-dir DIR` writes reference pages into
files and reports the result in the selected output mode. Supported output
modes are `pretty`, `json`, and `plain`.

Cache JSON reports expose their fields directly through `.entries` and similar
fields. Cache failures return a nonzero status with no stdout record. Plain cache output is the cache directory for `cache status`,
the key for `cache explain`, and the reclaimed entry count for `cache prune`.

### Refusals and repair

JSON failures use an `error` object with `code`, `message`, and an optional
`hint`. Plain and pretty output print the message and hint on stderr. These
refusals exit nonzero and include the repair in the final diagnostic:

| Refusal | Code | Repair |
|---|---|---|
| Missing required secret | `bad_request` | Follow the scoped `secrets set` command in the message, then submit a new run. `runs status` retains the same repair for members. |
| Local-key creation would leave the selected home, or a sealed store has no key | `bad_request` | Restore the existing key, or set `SPARKWING_SECRETS_KEY_FILE` to a private key file inside the selected `SPARKWING_HOME`. A new key cannot open values sealed under an old key. |
| TypeScript manifest has no `main` | `bad_request` | Set `"main": "index.ts"` in the named `package.json`, using the actual pipeline entry file. |
| Pipeline cache input is unreadable | `bad_request` | Restore read access for the current user to the named input, then retry. |
| Integer argument has the wrong type | `invalid_args` | Use a base-10 whole number with the named flag, such as `--n=42`. Supplied values may be masked. |
| Compiled pipeline cache entry fails verification | `integrity_failure` | Run `sparkwing cache prune --all-entries`, then repeat the original command to rebuild from source. Entries in use are skipped. |
| Downloaded artifact conflicts with its stored metadata | `conflict` | The diagnostic names the run, job and artifact. Ask the controller operator to restore that stored artifact from a trusted copy, then repeat the download. |

Artifact downloads also verify size and digest after transfer. A mismatch
returns `integrity_failure` and publishes no destination file. Signed URLs
and unrecognized storage response text stay out of the diagnostic.

## sparkwing run

`sparkwing run <pipeline> [flags...]`

Runs a pipeline from the nearest pipeline directory. Engine controls precede
`--`. All pipeline and job arguments follow it:

```bash
sparkwing run deploy -o json -- --environment staging
```

Unknown engine flags fail before execution setup. Local `run` accepts no
connection profile. Use `pipeline trigger --profile NAME` to submit to a remote
controller. The pipeline name selects the deployment shape.

For local execution, `--no-bincache` compiles a fresh Go pipeline executable with debug information.
`--hash-all-files` also hashes Git-ignored files outside Go's selected build
inputs, including local replacement modules. Compiled and embedded inputs are
always hashed regardless of Git ignore rules. Both options apply to initial
inspection and retained execution, including detached runs and retries.

Local `--priority front|back` resolves once against the controller's current
machine queue before submission. The sealed request retains the numeric rank.

The CLI resolves the configured pipeline name and SDK entrypoint separately.
The invoked alias remains visible to author code. `--allow-risk` authorizes
declared risk labels. The accepted request retains those permissions, including
through retry. Raw secret arguments never enter previews or public receipts.

`runs retry` requires `--failed` or `--all-jobs` and uses persisted seals. The
caller cannot replace the original source, risk permissions or captured
environment. Local, detached and initial-trigger execution still need their
final native bindings. See [rewrite integration](architecture.md).

### Agent-started runs

A run records the coding agent that started it on a person's behalf: run
views show "requested by alice, via agent claude-code". `sparkwing run` and
`sparkwing pipeline trigger` choose the label in this order:

1. `--agent NAME` sets or names the agent, such as
   `--agent claude-code:land-agent`; `--agent none` records no agent.
2. `SPARKWING_AGENT` does the same when the flag is absent, so an agent
   harness can name its lane once for every command it runs.
3. Otherwise the CLI detects a known coding-agent environment:

| Variable | Label | Source |
|---|---|---|
| `CODEX_THREAD_ID` set | `codex` | Codex CLI sets it in the commands it runs (observed in Codex CLI 0.160.0; the same signal Vercel's `@vercel/detect-agent` uses) |
| `GEMINI_CLI=1` | `gemini-cli` | [Gemini CLI shell tool](https://github.com/google-gemini/gemini-cli/blob/main/docs/tools/shell.md) |
| `CLAUDECODE=1` | `claude-code` | [Claude Code environment variables](https://code.claude.com/docs/en/env-vars); IDE extensions also set it in their integrated terminals |

An agent started from another inherits its parent's variables, so Codex and
Gemini CLI win over Claude Code. A label is at most 64 letters, digits, `.`,
`_`, `-` and `:` and starts with a letter or digit. Intake seals it with the
request. Retries and `--publish` keep it, and `runs status`, `runs list`, the
API and the console show it. The label is self-declared and display-only:
trust class, secrets, OIDC, cache scope, approvals and claims never read it.
`pipeline trigger --resume` refuses `--agent` because the sealed request is
authoritative. A controller older than the label refuses the field before writing
anything; the CLI then resends once without it and prints a notice that the
label was dropped.

### Retry reasons

`runs retry --reason TEXT` records why the retry should pass, such as
`--reason "flake: DNS timeout in TestX"` or `--reason "fixed X in commit Y"`.
The new run keeps it in its lineage as `retry_reason`; `runs status`,
`runs list`, the API and the console run view show it. A reason is one line of
at most 1024 bytes without control characters.

An agent must give a reason. `runs retry` resolves the agent the same way as
`sparkwing run` (`--agent`, then `SPARKWING_AGENT`, then the detected
environment) and sends it with the retry; the controller refuses a retry that
names an agent without a reason, and the CLI refuses it before connecting.
People are never asked for one: a retry without an agent label needs no
reason, even when the source run was started by an agent, because the
controller cannot tell who is retrying from the source run's label. A CLI older
than this field sends no agent, so the controller cannot require its reason.
A controller older than the field refuses it before writing anything; the CLI
then resends once without the reason and agent and prints a notice.

## Command groups

Top-level groups, each with its own `--help` and a full per-group page
indexed in [cli-reference.md](cli-reference.md):

| Group | For |
|---|---|
| `info` | Agent entrypoint card: what sparkwing is, what's in this repo, what to run next |
| `pipeline` | This repo's pipelines: list / describe / new / lint / plan / trigger / hooks / sparks |
| `run` | Run a pipeline locally: `sparkwing run <pipeline>` |
| `schedules` | Arm and manage local or controller schedules |
| `runs` | Inspect and manage runs: list / status / logs / stats / retry / cancel / prune, plus `approvals` and `annotations` |
| `repos` | The machine's fleet of sparkwing repos and their SDK pins: list / info / update / add / delete / prune |
| `queue` | `list` reads admission or a selected concurrency group. `priority` changes a queued run's rank. See [Queue views](diagnosing-admission.md#queue-views). |
| `cache` | The compiled pipeline binary cache and the docs cache: info / prune / explain / warm |
| `daemon` | The local controller: status / events / restart / stop |
| `version` | Composite CLI + SDK + sparks version card; `upgrade` changes the pinned SDK |
| `update` | Self-update the machine CLI and refresh managed units |
| `upgrade` | Upgrade and verify a repository's pinned SDK with its matching engine |
| `dashboard` | Local controller lifecycle and UI: start / stop / status / logs / install / uninstall |
| `doctor` | Sweep stray local step sessions and inspect controller findings, project toolchains and hooks |
| `profiles` | Private machine controller connections and credential files |
| `operator` | Deployment operational limits, object storage and service credentials |
| `tokens` | Team credential metadata, issuance, rotation and revocation |
| `runners` | Runner observations, enrollment and removal |
| `pools` | Team-admin reserved-pool access rules |
| `secrets` | Secrets in the local store, or controller-stored with `--profile`: set / get / list / delete / rotate |
| `debug` | Job inspection and debugging: resume / attach / env |
| `docs` | The embedded copy of this doc tree: list / read / search / migrations |
| `examples` | The worked-pipeline registry; `--example <example> --body` prints the source |
| `commands` | The full CLI surface as JSON (agent self-discovery) |
| `completion` | Shell completion script (`--shell bash\|zsh\|fish\|powershell`) |

## Conventions

- **Structured output.** List / describe / get verbs accept
  `-o pretty|json|plain` (pretty on terminals, JSON when piped). `-o` / `--output` is the one
  output-format selector across the CLI.
- **List output is one record per line.** A listing's `-o json` is
  NDJSON: one complete JSON object per line, no array and no
  pretty-printing, so `head -5` returns five whole records instead of a
  truncated document that parses as nothing. Read the stream a line at a
  time (`json.Decoder` in a loop, `jq -c .` with no `-s`, `while read
  line`, and similar readers). An empty listing is an empty stream. Describe, get, and status verbs return
  one compact JSON object.
- **Root flags.** `-C DIR`, `--profile NAME` and `-o FORMAT` may go before
  the verb, as in `sparkwing -C ~/code/other runs list`. It selects a local checkout before project discovery.
- **Profile addressing.** `--profile NAME` picks a private controller
  connection for that one command. Without it, or with `--profile=`, a
  command uses the local controller. `sparkwing run` executes locally and takes
  `--profile` only with `--route cloud` or `--route burst`. It can also use a
  profile that the [machine settings](machine-config.md#sections) name.
  `sparkwing pipeline trigger <pipeline> --profile NAME` submits remote work.
- **Required flags.** Marked `[required]` in `--help`; missing ones fail
  before any side effect.
- **Hidden entries.** Pipelines marked `hidden: true` don't appear in
  `pipeline list` or tab-complete but stay invocable by exact name. Pass
  `--all` to `pipeline list` to see them.

Repository updates apply to the selected checkout by default. Use
`repos update --dry-run` to preview and `--all-repos --yes` to apply across the
fleet. With `--in-place`, `--dry-run` reports the SDK pin without editing it.

## Agent discovery

Use the command index to find a command, then read its help:

```bash
sparkwing commands --search status
sparkwing runs status --help
sparkwing pipeline list -o json
sparkwing pipeline show --pipeline fictional-build -o json
sparkwing pipeline list --search fictional-build -o json
```

Command records carry `path`, `synopsis`, and `subcommand_count`.
Help supplies descriptions, flags, and examples. Hidden commands require
`--all`. See [Bounded discovery](#bounded-discovery) for pagination.

### Pipeline inspection

The describe schema uses the shared protocol v2 pipeline description. Project
metadata comes from the `pipelines:` block in `.sparkwing/sparkwing.yaml`.
Named `pipeline show` reads the selected SDK's current protocol response,
including with `--secrets`. A failed source build or protocol read fails the
command. Pipeline listings can use cached metadata. Named describe always reads
the selected SDK.
Engine selection and `info` read the SDK pin from the pipeline directory's
manifest and lockfile.
The YAML entrypoint selects the SDK registration for flags, help, secret
classification and risks, and planning and execution send it to the SDK. The
run context keeps the invoked pipeline name. Pass required planning inputs after `--`,
for example `sparkwing pipeline plan --pipeline deploy-prod -- --region us-east`.
Previews redact secret arguments while the SDK receives their execution values.
With `-o json`, each plan preview job includes its runner requirements in
`requires` and preferences in `prefers`, after applying checkout defaults and
pipeline overrides through the same settings resolver as execution. Unsupported
Cloud size selectors fail preview rather than appearing as `would_run`. Effective
labels containing registered secrets are refused before output. The host trims whitespace, removes
empty labels and deduplicates each list before returning it. Empty lists are
omitted. For example, repeated `" sparkwing-2cpu "` requirements appear as
`"requires":["sparkwing-2cpu"]`.

Use `sparkwing pipeline plan --pipeline deploy-prod --graph -o json` to export
the initial declarations as one `plan_graph` record. Pretty output shows the
graph and any controller profile pin. Plain output lists one declared job ID
per line.

JSON uses arrays for jobs, generators, steps, prerequisites and risks, even
when empty. `needs` lists hard prerequisites, `needs_if_present` lists
prerequisites the scheduler checks for as the graph expands, and
`needs_generated` identifies opaque generators whose members a job waits for.
`on_failure_of` names the failed prerequisite that would trigger a recovery
job. Artifact provenance alone creates no scheduler edge. An absent Boolean
means false, and `failure_policy` appears when the plan declares it.

A `guard` of `unknown` means the author declared a `SkipIf` predicate.
`none_declared` means the plan carries no such declaration. The
`unavailable` array names information the preview cannot resolve:
`generator_input_bindings`, `generated_job_templates`, `guard_input_bindings`,
`choice_paths`, and `runtime_outcomes`. The graph omits argument values and
callback handles other than generator IDs referenced by joins.

Graph mode validates step bounds using the host's step dependency rules.
`range_skip` gives the host's exclusion reason when a step falls outside the
window. `body_mode_if_reached` is `normal` without `--dry-run`. With
`--dry-run`, it is `dry_run_body`, `safe_real_body`, or `no_dry_run_body`.
These values describe how the host would handle the step if execution reached
it. The preview calls no step body, predicate, or generator.

## Headless hosts

SDK programs speak node protocol v2 to a host. They do not run or inspect a
pipeline independently. The host resolves the pinned SDK's verified engine before
installation and planning. A matching node protocol is part of that engine.

The local controller owns daemon lifecycle, state, queue and admission. A
foreground CLI hosts its run. The controller owns detached consumption.
Standalone CI runs the same controller runtime in process with its own home.
An unavailable shared controller does not authorize a second writer to its home.

The OS account's default controller and installed login services remain running
while idle. Private on-demand controllers exit after 20 minutes without work or
clients. The next CLI call starts a new controller. `sparkwing daemon stop` stops
one explicitly.
Machine updates refresh installed controller and timer units together.
See [local execution](local-execution.md#who-hosts-the-daemon).

## Bounded discovery

Use `sparkwing commands --search status` to find a command by path or
synopsis, then read that command's `--help`. The index sorts command paths
lexically and returns at most 40 command records. `--path` restricts a
subtree before query filtering and pagination. Child counts describe the
full visible registry, even when a child is outside the current page.

`docs list --search <topic>` returns at most 40 topic metadata records.
`docs search --search <question>` ranks matching sections before choosing
its 20-result page. Search records include a short snippet, without body
content. Read a selected hit with `docs read --topic <slug> --section
<start_line>`. Section selectors refer to the embedded docs in this binary;
they do not apply to web documents or multi-topic guides. `--body` on search
explicitly includes the bodies of the selected page.

All three indexes emit compact NDJSON by default when piped. A final
`kind: "page"` record reports `total`, `returned`, `limit`, `truncated`, and
`next_cursor` when another page exists. Pass that cursor with `--cursor`,
keeping the same filters and binary version. Command/topic cursors name the
last lexical path/slug; search cursors name the last ranked section as
`slug:start_line`. An unknown cursor fails instead of silently restarting.
Metadata records retain their existing selection fields; readers must
recognize the final page record separately from command and topic records.

`--limit` requires a positive count. Use `--cursor` to read the next page. Plain mode prints
paths or selectors only; continuation information goes to stderr. Pretty
mode includes a short page footer. Explicit `commands --format markdown`
exports the exhaustive reference and rejects search/pagination flags; a
`--path` export still selects the requested subtree. Use `--output plain`
when redirecting the Markdown artifact to a file.

Misspelled command words suggest the closest command in the same group. Run the
suggested command with `--help` to see its flags. An unknown flag on `runs list`
names the accepted flags and points to `--help`.

Invalid `runs list --since` durations include the example `--since 1h`.
Run-list HTTP limit refusals include `limit=1`; retry with a positive integer.

`runs status` in plain and pretty formats includes `started_at`, `finished_at`
and `duration` for the run, plus each job's start, finish and duration. Missing
timestamps or a duration without both timestamps appear as `-`. JSON retains
the controller's timestamps.
