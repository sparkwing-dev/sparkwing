<!-- GENERATED from the CLI command registry by `sparkwing commands --format markdown --output plain`. Do not edit by hand; regenerate with `bash bin/gen-cli-docs.sh`. -->
<!-- markdownlint-disable MD004 MD007 MD030 MD032 -->
# CLI reference: sparkwing runs

Every `sparkwing runs` command, flag, and argument, generated from the CLI's own command registry. All command groups are indexed in [cli-reference.md](cli-reference.md).

## `sparkwing runs`

Inspect and control pipeline runs

Inspect past runs, read logs and artifacts, or cancel and retry work. Use a run ID from runs list.

### Subcommands

- `annotations` -- Read or append persistent job + step annotations
- `approvals` -- List approval gates (pending and history)
- `artifacts` -- List or download a run’s committed artifact files
- `cancel` -- Request cancellation of in-flight runs
- `grep` -- Search run log text
- `list` -- List recent pipeline runs
- `logs` -- Print a run's logs
- `prune` -- Delete finished runs older than a threshold, or by id
- `pin` -- Keep runs from retention until they are unpinned
- `unpin` -- Return pinned runs to the retention rules
- `retry` -- Trigger fresh runs copying pipeline + args from old ones
- `stats` -- Report run counts, success rate, and duration percentiles
- `timing` -- Split recent runs' time into waiting, setup and running per job
- `status` -- Read one run's status, attempts, notices and selected view

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

### Examples

```sh
# Find a run to inspect
sparkwing runs list
```

## `sparkwing runs annotations`

Read or append persistent job + step annotations

Read or add annotations attached to a run.

### Subcommands

- `add` -- Append an annotation to a job or step
- `list` -- List annotations on a run

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing runs annotations add`

Append an annotation to a job or step

Add an info annotation to a job or step in a run.

Plain emits run/job[/step]. JSON retains the controller replay result.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. (required) |
| `--job JOB` | Job within the selected run. |
| `--step STEP_ID` | Step within the selected job. |
| `--message TEXT` | Text of the info-level annotation to attach to the job, or to the step named by --step. (required) |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing runs annotations list`

List annotations on a run

List the annotations recorded for a run.

JSON emits job_id, optional step_id, level, message and source location per annotation. Plain emits one message per line, with line breaks replaced by spaces.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. (required) |
| `--job JOB` | Job within the selected run. |
| `--step STEP_ID` | Step within the selected job. |
| `--steps` | Also list annotations recorded on the run's steps, not only those on its jobs; --step implies this. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing runs approvals`

List approval gates (pending and history)

List pending approvals and approve or deny a waiting job.

### Subcommands

- `approve` -- Approve a pending approval-gate job
- `deny` -- Deny a pending approval-gate job
- `list` -- List pending approvals (or one run's history)

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |

## `sparkwing runs approvals approve`

Approve a pending approval-gate job

Approve a waiting job so the run can continue.

The controller derives the approver from authentication. Plain emits run/job. JSON includes the approval and replay result.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run ID` | Run ID or per-team run number. (required) |
| `--job JOB` | Job within the selected run. (required) |
| `--comment STR` | Comment recorded with the approval. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing runs approvals deny`

Deny a pending approval-gate job

Deny a waiting job and stop it from continuing.

The controller derives the approver from authentication. Plain emits run/job. JSON includes the approval and replay result.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run ID` | Run ID or per-team run number. (required) |
| `--job JOB` | Job within the selected run. (required) |
| `--comment STR` | Comment recorded with the denial. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing runs approvals list`

List pending approvals (or one run's history)

List pending approvals across runs, or the approvals and decisions for one run with --run.

Without --run, list pending approvals. With --run, include resolved history. Plain emits run/job.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing runs artifacts`

List or download a run’s committed artifact files

List or download the files a run published as artifacts.

List files from each job's committed Artifacts manifest. --job narrows the list to one job. Unfinished jobs and absent or expired manifests yield no files. Missing or corrupt retained manifests fail listing; missing or corrupt file bytes fail download.

Listings default to 40 files in job and path order. Use a positive --limit and continue with --cursor using the same run and job filters. JSON emits artifact records followed by a page record with returned, limit, truncated and next_cursor. Plain prints paths and sends continuation guidance to stderr.

Fetch one exact manifest path with --job, --path and --dest. The destination must not exist. Downloads verify the file's size and SHA-256 before publication. JSON download records carry run_id, job_id, path, digest, size, mode and saved_to. Signed download URLs stay private. --limit and --cursor apply only to listings.

Reads use the selected controller profile or the local controller and require current team membership with runs.read. Execution claims and cache-only data credentials cannot use this read surface.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. (required) |
| `--job JOB_ID` | List only this job's files; required for a download. |
| `--path PATH` | Exact path in the committed manifest to download; requires --job and --dest. |
| `--dest FILE` | Write the verified file to this new destination; its parent directory must exist. |
| `--limit N` | Maximum number of records to print, at least one. Continue with --cursor when more exist. |
| `--cursor CURSOR` | Continue from next_cursor using the same filters. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# List a run's artifacts
sparkwing runs artifacts --run RUN_ID
```

## `sparkwing runs cancel`

Request cancellation of in-flight runs

Ask a running or queued run to stop. Jobs already running receive cancellation.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. (required) |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# Cancel a run
sparkwing runs cancel --run RUN_ID
```

## `sparkwing runs grep`

Search run log text

Search recorded log lines across runs. Filter by pipeline, run or time to narrow the results.

Search controller logs across matching runs. Filters apply before the run page limit. --max-matches limits matches per log subject, with zero meaning uncapped.

JSON emits matching records and a page record with next_cursor and truncated. Quiet JSON emits run_id records and sends continuation metadata to stderr. Plain emits matching lines, or run IDs with --quiet.

--run searches one run's logs and prints its matching records in the runs logs formats. The cross-run filters, --limit, --max-matches, --quiet and --cursor do not apply to it.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. |
| `--job JOB` | Job within the selected run. |
| `--grep PATTERN` | Show only log lines matching this text. Required. |
| `--since DURATION` | Search only runs that started within this lookback, such as 24h, 7d or 2w; 0 sets no bound, and the later of --since and --started-after wins. With --run, search only lines within it. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |
| `--pipeline NAME` | Pipeline name. |
| `--status STATUS` | Search only runs whose status matches exactly; prefix with ! to exclude a status. |
| `--branch BRANCH` | Search only runs on this exact branch name; several names match any of them, and a ! prefix excludes a branch. Repeatable; comma-separated values are accepted. |
| `--sha PREFIX` | Search only runs whose commit SHA starts with this prefix, ignoring case; prefix with ! to exclude. |
| `--started-after DATE` | Search only runs that started at or after this time: today, yesterday, a lookback such as 7d, YYYY-MM-DD, YYYY-MM-DD HH:MM:SS or RFC 3339, in local time. |
| `--started-before DATE` | Search only runs that started at or before this time, in the same formats as --started-after. |
| `--limit N` | Maximum number of runs searched per page, 50 by default and at least one. Continue with --cursor when more exist. |
| `--max-matches N` | Most matching lines returned from each job or owner log, 5 by default; zero removes the cap. |
| `-q, --quiet` | Print each matching run ID once instead of the matching lines. |
| `--cursor CURSOR` | Continue from next_cursor using the same filters. |

### Examples

```sh
# Search the last day's logs
sparkwing runs grep --grep timeout --since 24h

# Search one run's logs
sparkwing runs grep --run RUN_ID --grep timeout
```

## `sparkwing runs list`

List recent pipeline runs

List recent runs with their IDs and outcomes. Use the ID to inspect status or read logs.

Read runs through the selected controller. Filters apply before pagination. Runs are ordered by descending team number. --since accepts days and weeks, such as 7d or 2w.

JSON emits compact run records and a page record with next_cursor and truncated. Quiet JSON emits id records and sends continuation metadata to stderr. Plain emits run IDs.

A running run in which no job is executing names the job that has waited longest, its reason and its wait. JSON carries the same text in waiting. Listing a running run costs one more read of the running runs' details.

--by-pipeline totals every matching page and retains the newest --sparkline statuses. --group-by run|job|step requires --status failed and groups the selected page.

--wait blocks until a matching run appears. --follow reads every newer matching run between polls. Grouped follow output describes each new batch. Interrupted or timed-out waits exit 3. A refused read (not found, unauthenticated or forbidden) exits 4, which retrying cannot change.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--pipeline NAME` | Pipeline name. |
| `--status STATUS` | List only runs whose status matches exactly; prefix with ! to exclude a status. |
| `--branch BRANCH` | List only runs on this exact branch name; several names match any of them, and a ! prefix excludes a branch. Repeatable; comma-separated values are accepted. |
| `--sha PREFIX` | List only runs whose commit SHA starts with this prefix, ignoring case; prefix with ! to exclude. |
| `--error SUBSTR` | List only runs whose recorded failure text, from run failures, job details and attempt failure reasons, contains this text, ignoring case. |
| `--search QUERY` | Text to match against record names and summaries; log text is not searched. |
| `--since DURATION` | List only runs that started within this lookback, such as 24h, 7d or 2w; 0 sets no bound, and the later of --since and --started-after wins. |
| `--started-after DATE` | List only runs that started at or after this time: today, yesterday, a lookback such as 7d, YYYY-MM-DD, YYYY-MM-DD HH:MM:SS or RFC 3339, in local time. |
| `--started-before DATE` | List only runs that started at or before this time, in the same formats as --started-after. |
| `--finished-after DATE` | List only runs that finished at or after this time, in the same formats as --started-after; unfinished runs are left out. |
| `--finished-before DATE` | List only runs that finished at or before this time, in the same formats as --started-after; unfinished runs are left out. |
| `--limit N` | Maximum number of records to print, at least one. Continue with --cursor when more exist. |
| `--cursor CURSOR` | Continue from next_cursor using the same filters. |
| `-q, --quiet` | Print only run IDs, or only pipeline names or group keys with --by-pipeline or --group-by. |
| `--by-pipeline` | Print one row per pipeline with run and failure totals, the last run and recent statuses, read across every matching page. |
| `--sparkline N` | Number of recent statuses kept for each pipeline with --by-pipeline, 30 by default. |
| `--style STYLE` | Characters used to draw the recent-status sparkline in pretty --by-pipeline output, ascii by default. |
| `--repo OWNER/NAME` | Repository identity as owner/name. Naming a repository grants no access. Repeatable; comma-separated values are accepted. |
| `--root-only` | List only top-level runs, leaving out runs started by another run. |
| `--group-by KEY` | Group the failed runs on this page by run, job or step, with counts and a sample error; requires --status failed and cannot be used with --by-pipeline. |
| `--wait` | Poll every 2 seconds until at least one matching run exists, exiting 3 if --wait-timeout passes first. |
| `--wait-timeout DURATION` | How long --wait polls before giving up, as a Go duration such as 30s or 5m, 2m by default; ignored without --wait. |
| `-f, --follow` | Keep streaming until the observed work finishes. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# Show recent runs
sparkwing runs list

# Show failed runs of one pipeline
sparkwing runs list --pipeline build --status failed
```

## `sparkwing runs logs`

Print a run's logs

Read recorded logs for a run, or follow new lines until it finishes.

Read job-attempt and trigger, plan or eval logs through the controller. --job selects a job. --tree includes descendants. --events-only and --no-events select lifecycle events or output.

Every read consumes all available pages. Without --follow, a snapshot with pending final log segments reports logs incomplete and exits 3. --follow waits for new records until final log segments are complete. An interrupted observation exits 3. A run that does not exist or that the credential cannot read exits 4; stop polling on 4.

JSON emits tagged log records. Plain emits log lines. Pretty starts each line with its job, leaves out scheduling events, and ends a failed run with each failed job's step and error and the commands to read its log and retry it. Search log text with runs grep.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. Required. |
| `--job JOB` | Job within the selected run. |
| `--tail N` | Print only the last N lines of each job or owner log; by default every line is printed. |
| `--head N` | Print only the first N lines of each job or owner log; cannot be combined with --tail. |
| `--lines A:B` | Print only lines A through B, inclusive and counted from 1, of each job or owner log. |
| `--since DURATION` | Print only lines and events within this lookback, such as 10m or 2d, keeping lines without a timestamp. |
| `--tree` | Also include logs from the runs this run started, and from the runs those started. |
| `--events-only` | Print only lifecycle events, leaving out log output. |
| `--no-events` | Print only log output, leaving out lifecycle events. |
| `-f, --follow` | Keep streaming until the observed work finishes. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |
| `--cursor CURSOR` | Continue from next_cursor using the same filters. |

### Examples

```sh
# Read a run's logs
sparkwing runs logs --run RUN_ID

# Follow one job's log while it runs
sparkwing runs logs --run RUN_ID --job build --follow
```

## `sparkwing runs pin`

Keep runs from retention until they are unpinned

Keep a run whatever its age or the retention limits, for example a release you may need to inspect later.

A pinned run is kept by retention whatever its age or the limits, and deleting it is refused until it is unpinned. Its logs and outputs still expire on their own schedule.

The run's creator or a team admin may pin it. Repeat --run or use --run - for IDs on stdin. JSON emits the pin or a structured failure per run. Plain emits pinned run IDs.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. Repeatable; comma-separated values are accepted. (required) |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# Keep a run from retention
sparkwing runs pin --run RUN_ID
```

## `sparkwing runs prune`

Delete finished runs older than a threshold, or by id

Remove old run history, locally or on a controller with --profile. Use --dry-run to preview what would be deleted.

Select --run, including --run - for IDs on stdin, or --older-than. Age selection reads every page and includes only terminal runs started before the cutoff. A failed selection deletes nothing.

--dry-run prints the selected IDs without deleting. Prune deletes exactly the runs named or selected, including the latest runs of a branch that automatic retention keeps; the controller refuses a pinned run, a run a live run still reads from and a run with uploads in progress, each with the reason. JSON reports the selected run and any structured failure. Plain emits acknowledged run IDs.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--older-than DURATION` | Delete every finished run that started longer ago than this, such as 72h, 30d or 4w; cannot be combined with --run. |
| `--run RUN_ID` | Run ID or per-team run number. |
| `--dry-run` | Show what would change without changing anything. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing runs retry`

Trigger fresh runs copying pipeline + args from old ones

Start a new run using a previous run's inputs. Select failed jobs to avoid repeating successful work.

Select --failed to reuse successful jobs or --all-jobs to execute the sealed plan again. Retry preserves the source request, plan, source trust and actor. The controller records the retrier separately.

A run started from a checkout with uncommitted changes cannot be retried, because Sparkwing does not save the changes. Staged, unstaged and untracked files count; files Git ignores and edits hidden with skip-worktree or assume-unchanged do not. Start a new run with the same arguments instead. A run started from a clean checkout is retried at the same commit, even if you have edited the checkout since. A run recorded by an earlier version, an earlier controller or a pipeline pinned to an earlier engine does not say whether it had changes, so its retry runs the recorded commit without them.

Reuse requires readable source results in the retry's data scope. Missing, expired or host-confined results can make a successful job run again. Run status lists a job in `retry.reused` only after its source result has been materialized without an execution attempt.

Repeat --run or use --run - for newline-separated IDs on stdin. JSON emits one safe receipt or structured failure per source run. Plain emits new run IDs. Local and remote retries use the same controller API.

--reason records why the retry should pass on the new run, shown by runs list and runs status. It is required when an agent retries: the CLI detects Claude Code, Codex and Gemini CLI, or reads --agent or SPARKWING_AGENT, and the controller refuses an agent's retry without a reason. --agent none opts out.

An agent retry without --reason exits 2 with bad_request. The repair hint asks for --reason saying why the retry should pass, such as --reason "flake: DNS timeout in TestX" or --reason "fixed X in commit Y".

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. Repeatable; comma-separated values are accepted. (required) |
| `--failed` | Start a new run that reuses the source run's successful jobs and runs the rest again. |
| `--all-jobs` | Start a new run that runs every job of the source run's plan again. |
| `--reason TEXT` | Why the retry should pass, such as "flake: DNS timeout in TestX" or "fixed X in commit Y"; recorded on the new run and required when an agent retries. |
| `--agent NAME` | Coding agent requesting the retry, such as claude-code:land-agent; an agent must give --reason, and none records no agent. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# Retry only the failed jobs of a run
sparkwing runs retry --run RUN_ID --failed
```

## `sparkwing runs stats`

Report run counts, success rate, and duration percentiles

Summarize run outcomes and execution times over a selected period.

Read every matching root-run page through the selected controller. --since accepts days and weeks. JSON emits pipeline counts, success percentage, mean duration and nearest-rank P50 and P95. Plain emits pipeline names.

--sizing reads the resolved CPU and memory charge, its source and the measurements behind it, for each pipeline and job, from a machine's local controller. JSON emits one record per pipeline with a null rollup, and text prints -, where nothing was measured; a zero is a measured zero. Plain emits pipeline names. --reset selects one --pipeline or --all-pipelines --yes and preserves resource pins. --since applies to run statistics only.

Sizing reset requires an authorized controller route. Until that contract exists the adapter returns policy_missing without changing state.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--pipeline NAME` | Pipeline name. |
| `--since DURATION` | Count only top-level runs that started within this lookback, such as 7d or 2w; by default every run counts. |
| `--sizing` | Show the controller's learned resource sizing for each job instead of run statistics. |
| `--reset` | Clear learned sizing for --pipeline or --all-pipelines while keeping resource pins; the controller has no route for this yet, so it fails with policy_missing and changes nothing. |
| `--all-pipelines` | Apply --reset to every pipeline; requires --reset and --yes. |
| `--yes` | Confirm a destructive change without prompting. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

## `sparkwing runs status`

Read one run's status, attempts, notices and selected view

Show a run's outcome and jobs. Follow it to wait for a final result.

Show when the run was created and, for an unclaimed local run with a saturated runner, the runner slots in use.

DETAIL gives each job that has not started, or that paused after starting, the one reason it waits, and counts the wait from when the job became ready, or from when its whole run began to wait. A started job shows its whole time from ready to start. JSON carries status_detail, waiting_since and waited_ms. When no job of a running run is executing, the status line says so and names the job that has waited longest.

Read the same public run detail through a controller profile or the local controller. Numeric run selectors are per-team numbers.

Views: summary, timeline, receipt, errors, tree. Summary includes recorded failing steps and errors for failed jobs. Pretty summary and timeline list the attempts of each job that ran more than once or changed state after its only attempt, with each attempt's recorded outcome and reason. A later attempt on the same claim is an application retry under the job's retry policy. Run status does not record why a job was claimed again or why no further attempt ran. Incomplete or inconsistent attempt records are listed without explaining transitions. --steps includes all recorded steps. Receipts retain the controller's hashes and settled cost.

--follow streams observations until the run ends. Exit 0 means success or a completed dry run, 1 means a failed or cancelled run, 2 means invalid usage, 3 means the observation is incomplete and may be retried, and 4 means the run does not exist or the credential cannot read it, so polling again will not help. --exit-zero suppresses terminal failure only.

Cloud awards awaiting activation show "Waiting for dedicated Cloud capacity" with elapsed time. Missing shared pool configuration for the requested hardware class ends the unit as cloud_capacity_unconfigured, releases its credit hold, and gives support@sparkwing.dev a run reference. A closed Cloud budget breaker ends a unit that needs a fresh node as cloud_capacity_unavailable the same way. JSON preserves run details and notices: one document per observation, so --follow and the errors view (one record per failed job) are NDJSON. The exit code carries the outcome, and no error document follows the observation. Plain summary prints the run status, every job's status and outcome, and failure details. Errors prints failed job IDs, tree prints run IDs, and receipt prints the receipt hash. --steps adds recorded steps to summary and tree output.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. (required) |
| `-f, --follow` | Keep streaming until the observed work finishes. |
| `--steps` | Include every recorded step in summary and tree output, not only the failing steps summary shows by default. |
| `--exit-zero` | Exit 0 when the run ended failed or cancelled; invalid usage and incomplete observations still exit nonzero. |
| `--view VIEW` | Which view of the run to print, summary by default. |
| `--width N` | Width in characters of the timeline view's bars, 60 by default. |
| `--timeout DURATION` | With --follow, stop after this Go duration, such as 30m, and exit 3 if the run has not ended; refused without --follow. |
| `--poll DURATION` | Time between checks of the run with --follow, as a Go duration, 3s by default. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# Show a run's jobs and outcome
sparkwing runs status --run RUN_ID

# Wait until a run finishes
sparkwing runs status --run RUN_ID --follow
```

## `sparkwing runs timing`

Split recent runs' time into waiting, setup and running per job

Compare recent pipeline timings and find the jobs that take the most time.

Read the newest finished root runs of one pipeline, skipping dry runs, with their jobs, steps and lifecycle events, through the selected controller.

Each job's window, from its first ready event to its end, splits into queue (ready to claimed), admit (claimed to started: concurrency and machine admission, then source checkout), approval, setup (started to the attempt's first step: compile and cache restore), running (any step in progress) and gap (a started job with no step in progress). Each run's wall splits into the most advanced phase any job was in, plus idle when no job is active, so the phases always sum to the wall.

Created to sealed measures time from run creation through plan acceptance. Text and JSON report it per run and in aggregate when both timestamps are available.

Step times carry the runner's clock and lifecycle events the store's; a job whose steps fall outside its window has them moved by one offset, reported as step_clock_shift_ns and in the text.

Text prints run-level and per-job P50 and P90, the five longest waits, and failed jobs grouped by job, failing step of the final attempt and reason; a job with several failing steps counts under each, and cancellations caused by an upstream failure or a cancel request are left out. Both formats show at most --top jobs, slowest first, and --top failure groups, most frequent first (20 each by default); --job selects the jobs the job, wait and failure sections cover. JSON emits one run record per run, the job and failure records, a summary record, and a final page record with the totals and whether any were left out.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--pipeline NAME` | Pipeline name. (required) |
| `--last N` | Number of finished runs to read, newest first, 20 by default. Must be at least 1. |
| `--job JOB` | Report only these jobs in the job, wait and failure sections; run-level phases still cover every job. Repeatable; comma-separated values are accepted. |
| `--top N` | Most jobs and most failure groups to show, 20 by default; the page record and text say how many were left out. Must be at least 1. |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# Compare recent build timings
sparkwing runs timing --pipeline build
```

## `sparkwing runs unpin`

Return pinned runs to the retention rules

Let retention delete a run you pinned once it is past the retention limits.

Unpinning returns a run to the retention rules. The run's creator or a team admin may unpin it. Repeat --run or use --run - for IDs on stdin. JSON emits the pin or a structured failure per run. Plain emits unpinned run IDs.

### Flags

| Flag | Description |
|---|---|
| `-o, --output FORMAT` | Pretty on a terminal; JSON when piped; explicit format wins. Values: pretty, json, plain. |
| `-C, --checkout PATH` | Resolve the project from this local checkout path. |
| `-h, --help` | Show command help without executing. |
| `--help-all` | Include uncommon flags in command help. |
| `--run RUN_ID` | Run ID or per-team run number. Repeatable; comma-separated values are accepted. (required) |
| `--profile NAME` | Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller. |

### Examples

```sh
# Let retention delete a run again
sparkwing runs unpin --run RUN_ID
```
