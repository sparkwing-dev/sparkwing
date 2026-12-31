package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
)

func surfaceHelp(surface clisurface.Command) Command {
	command := Command{
		Path:        surface.Path,
		Synopsis:    commandSynopses[surface.Path],
		Description: strings.Join(surface.Rules, "\n\n"),
		Hidden:      surface.Hidden,
	}
	switch surface.Path {
	case "sparkwing":
		command.Description = "Run pipelines locally with run, or submit them to a controller with pipeline trigger. Use commands --search to find commands and --help for their flags."
		command.Examples = []Example{{"Run a pipeline locally", "sparkwing run build"}, {"Inspect a pipeline", "sparkwing pipeline show --pipeline build"}, {"Sign in to the local dashboard", "sparkwing dashboard open"}}
	case "sparkwing commands":
		command.Description = "Search command paths and summaries. Lists return bounded pages and a next_cursor when more matches exist. Markdown export includes the full selected command tree."
		command.Examples = []Example{{"Find status commands", "sparkwing commands --search status"}, {"Export the reference", "sparkwing commands --format markdown --output plain"}}
	}
	if intro, ok := commandIntros[surface.Path]; ok {
		command.Description, command.Details = intro, strings.Join(surface.Rules, "\n\n")
	}
	if examples, ok := commandExamples[surface.Path]; ok {
		command.Examples = examples
	}
	if command.Synopsis == "" {
		command.Synopsis = strings.TrimPrefix(surface.Path, "sparkwing ")
	}
	if surface.PipelineArgument {
		command.PosArgs = []PosArg{{Name: "<pipeline>", Desc: "Pipeline name", Required: !surface.PipelineOptionalOnResume}}
	}
	if surface.PipelineArgsAfterSeparator {
		command.UsageSuffix = "[-- <pipeline args>...]"
	}
	for _, flag := range append(clisurface.GlobalFlags(), surface.Flags...) {
		spec := surfaceFlag(surface.Path, flag)
		spec.Hot = briefFlags[surface.Path+" --"+flag.Name]
		if flag.Name == "limit" && spec.Desc == flagDescriptions["limit"] {
			if slices.ContainsFunc(surface.Flags, func(other clisurface.Flag) bool { return other.Name == "cursor" }) {
				spec.Desc += " Continue with --cursor when more exist."
			} else {
				spec.Desc += " Raise it to include older records."
			}
		}
		if surface.Path == "sparkwing commands" && flag.Name == "path" {
			spec.Desc = "Command path prefix, with or without the sparkwing binary name."
		}
		if flag.Name == "token" && flag.Argument == "TOKEN" {
			spec.Desc = "Controller credential."
		}
		command.Flags = append(command.Flags, spec)
		if flag.Name == "profile" {
			command.ReachesController = true
		}
	}
	return command
}

func surfaceFlag(path string, flag clisurface.Flag) FlagSpec {
	spec := FlagSpec{
		Name: flag.Name, Short: flag.Short, Argument: flag.Argument,
		Desc: flag.Meaning, Required: flag.Required,
		RequiresFlags: flag.Requires, ConflictsWith: flag.Conflicts,
		Type: FlagString,
	}
	if spec.Desc == "" {
		spec.Desc = commandFlagDescriptions[path+" --"+flag.Name]
	}
	if spec.Desc == "" {
		spec.Desc = flagDescriptions[flag.Name]
		if flag.Name == "profile" && flag.Required {
			spec.Desc = "Controller connection profile from your config. Must be supplied explicitly."
		}
	}
	if len(flag.Values) > 0 {
		spec.Desc += " Values: " + strings.Join(flag.Values, ", ") + "."
	}
	if flag.HasMinimum && flag.Name != "limit" {
		spec.Desc += fmt.Sprintf(" Must be at least %d.", flag.Minimum)
	}
	switch {
	case flag.Argument == "":
		spec.Type = FlagBool
	case flag.Repeatable:
		spec.Type = FlagStringSlice
		spec.Desc += " Repeatable; comma-separated values are accepted."
	case flag.Argument == "N" || flag.Argument == "START_LINE":
		spec.Type = FlagInt
	case flag.Argument == "DURATION":
		spec.Type = FlagDuration
	}
	return spec
}

func surfaceCommand(path string) Command {
	for _, command := range clisurface.Registry() {
		if command.Path == path {
			return surfaceHelp(command)
		}
	}
	panic("unregistered command: " + path)
}

// #nosec G101 -- This is public CLI help text, not a credential value.
const operatorTokensCreatePrincipalDescription = "Name of the service the credential is issued to; the controller requires it."

// #nosec G101 -- This is public CLI help text, not a credential value.
const operatorTokensCreateTypeDescription = "Kind of credential to issue, service by default; deployment is refused by this command."

// #nosec G101 -- This is public CLI help text, not a credential value.
const operatorTokensListIncludeRevokedDescription = "Also list credentials that have been revoked."

// #nosec G101 -- This is public CLI help text, not a credential value.
const operatorTokensListTypeDescription = "List only credentials of this kind."

// #nosec G101 -- This is public CLI help text, not a credential value.
const secretsSetFileDescription = "Read the value from this file, which must be a regular file owned by you or root and not writable by group or others."

// #nosec G101 -- This is public CLI help text, not a credential value.
const secretsSetSharedDescription = "Store a team-wide secret that every pipeline of every repository in the team reads, including uploaded, local and --runner here runs."

// #nosec G101 -- This is public CLI help text, not a credential value.
const tokensCreateAllowTeamAdminDescription = "Ask for team.admin on a token minted from a signed-in account session, which then expires within 30 days; a token minted with a profile token gets team.admin whenever that token holds it, and ignores this flag."

var commandFlagDescriptions = map[string]string{
	"sparkwing dashboard open --host":                          "Exact DNS name from dashboard.allowed_hosts for an HTTPS sign-in link through Tailscale Serve.",
	"sparkwing __complete --kind":                              "Which completion candidates to print for the given command words.",
	"sparkwing billing request-tier --message":                 "What you need, sent to the operators with the team's standing and payment history.",
	"sparkwing billing request-tier --tier":                    "Standing tier to request.",
	"sparkwing cache status --all-entries":                     "List every managed cache entry instead of the 10 most recently used.",
	"sparkwing cache status --docs":                            "Report on the downloaded web docs cache instead of the pipeline binary cache; other flags are ignored.",
	"sparkwing cache prune --all-entries":                      "Remove every binary cache entry that is not in use, ignoring the size and entry ceilings.",
	"sparkwing cache prune --docs":                             "Clear the downloaded web docs cache instead of pruning the binary cache; the size and entry flags are ignored.",
	"sparkwing cache prune --max-bytes":                        "Remove least recently used entries until the binary cache is at most this size, overriding the configured ceiling; zero means no size limit.",
	"sparkwing cache prune --max-entries":                      "Remove least recently used entries until the binary cache holds at most this many, overriding the configured ceiling; zero means no entry limit.",
	"sparkwing cache warm --clear-cache":                       "Remove every unused pipeline binary cache entry on this machine before building, so the build starts cold.",
	"sparkwing daemon events --explain":                        "Print the complete admission timeline for the --run run and all its descendant runs, without pagination.",
	"sparkwing daemon events --incarnation":                    "Show only events from this numbered controller start, the N in the #N.seq column; zero shows every start.",
	"sparkwing daemon events --kind":                           "Show only events of this kind.",
	"sparkwing daemon events --since":                          "Show only events recorded within this lookback, such as 30m, 12h, 7d or 2w.",
	"sparkwing daemon profile --dest":                          "Write the profile to this new file; its parent directory must exist.",
	"sparkwing daemon profile --seconds":                       "Sample a cpu, mutex or block profile for this many seconds, at most 60.",
	"sparkwing daemon profile --type":                          "Profile to capture.",
	"sparkwing dashboard logs --tail":                          "Number of most recent log lines to print, 40 by default; with --follow, lines before streaming starts.",
	"sparkwing debug attach --namespace":                       "Kubernetes namespace to pass to kubectl exec, overriding the namespace recorded for the job's pod.",
	"sparkwing docs list --guides":                             "List the embedded reading guides and the topics each covers instead of topic pages.",
	"sparkwing docs list --no-cache":                           "Fetch from sparkwing.dev without using the local docs web cache; has no effect without --web.",
	"sparkwing docs list --version":                            "Docs version to list; without --web it must match this CLI's embedded version or latest.",
	"sparkwing docs list --versions":                           "List the docs versions embedded in this CLI, adding the ones published on sparkwing.dev with --web.",
	"sparkwing docs list --web":                                "List topics from sparkwing.dev for the selected version instead of the docs embedded in this CLI.",
	"sparkwing docs migrations --from":                         "Combine every migration guide released after this version, from the beginning by default.",
	"sparkwing docs migrations --no-cache":                     "Fetch from sparkwing.dev without using the local docs web cache; has no effect without --web.",
	"sparkwing docs migrations --to":                           "Combine every migration guide up to and including this version, the newest by default.",
	"sparkwing docs migrations --version":                      "Print the migration guide for this one release.",
	"sparkwing docs migrations --web":                          "Read migration guides from sparkwing.dev instead of the copies embedded in this CLI.",
	"sparkwing docs read --guide":                              "Read this embedded guide instead of a topic; cannot be combined with --topic, --web, --version or --no-cache.",
	"sparkwing docs read --no-cache":                           "Fetch from sparkwing.dev without using the local docs web cache; has no effect without --web.",
	"sparkwing docs read --version":                            "Docs version to read; without --web it must match this CLI's embedded version or latest.",
	"sparkwing docs read --web":                                "Read the topic from sparkwing.dev instead of the copy embedded in this CLI.",
	"sparkwing docs search --topics":                           "Return matching topic pages instead of individual section hits.",
	"sparkwing doctor --timeout":                               "Longest time to spend inspecting the machine and local controller, 10s by default.",
	"sparkwing examples --category":                            "List only examples in this category.",
	"sparkwing examples --cloud":                               "List only examples for this cloud, plus examples not tied to any cloud.",
	"sparkwing examples --example":                             "Show one example's manifest and readme instead of listing examples; --category, --cloud and --language are ignored.",
	"sparkwing examples --language":                            "List only examples in this language: go or typescript.",
	"sparkwing info --first-time":                              "Print a welcome card with missing prerequisites and first commands to try; ignored with --for-agent.",
	"sparkwing info --for-agent":                               "Print the agent orientation block with this repository's current state instead of the summary table.",
	"sparkwing operator warm-capacity set --class":             "Cloud hardware class, such as sparkwing-2cpu.",
	"sparkwing operator warm-capacity set --mode":              "off, manual or auto.",
	"sparkwing operator warm-capacity set --count":             "Warm nodes to hold in manual mode, zero by default.",
	"sparkwing operator warm-capacity set --min":               "Minimum warm nodes in auto mode, zero by default.",
	"sparkwing operator warm-capacity set --max":               "Maximum warm nodes in auto mode, zero by default.",
	"sparkwing operator warm-capacity set --start-time-target": "Positive job start-time target as a duration, 20s by default.",
	"sparkwing operator limits set --setting":                  "Name of the operational guard to change, as operator limits show lists it.",
	"sparkwing operator limits set --value":                    "New value for the guard as a nonnegative integer; a value above the deployment's ceiling is refused, not clamped.",
	"sparkwing operator secrets rotate --verify":               "Change nothing and count the rows that still open only under the previous key; retire that key once this reports zero and nothing unreadable.",
	"sparkwing operator teams create --display-name":           "Human-readable name for the new team, the slug by default.",
	"sparkwing operator teams create --team":                   "Slug for the new team; a slug that exists or was retired is refused.",
	"sparkwing operator teams reissue-admin --team":            "Slug of an existing team that nobody signs in to.",
	"sparkwing operator teams reissue-admin --revoke-previous": "Compromise response: also revoke every earlier administrator credential of the team, including earlier reissues, and every token and session derived from them, at once. Omit it for routine renewal.",
	"sparkwing operator teams show --job-namespace":            "Kubernetes namespace this deployment runs Cloud Jobs in; the team's node label value is derived from it and the team.",
	"sparkwing operator teams show --team":                     "Slug of the team to show.",
	"sparkwing operator tokens create --principal":             operatorTokensCreatePrincipalDescription,
	"sparkwing operator tokens create --ttl":                   "Lifetime of the new credential in whole seconds or a duration; omitted or zero issues a credential that never expires.",
	"sparkwing operator tokens create --type":                  operatorTokensCreateTypeDescription,
	"sparkwing operator tokens list --include-revoked":         operatorTokensListIncludeRevokedDescription,
	"sparkwing operator tokens list --type":                    operatorTokensListTypeDescription,
	"sparkwing operator tokens rotate --grace":                 "How long the old credential keeps working after rotation, in whole seconds or a duration, 24h by default; zero revokes it at once.",
	"sparkwing operator tokens rotate --ttl":                   "Lifetime of the replacement credential in whole seconds or a duration; omitted or zero keeps the old credential's remaining lifetime.",
	"sparkwing overflow set --minutes":                         "Monthly Cloud overflow allowance in minutes; zero stops new Cloud overflow while local and registered-machine work stays eligible.",
	"sparkwing overflow set --uncapped":                        "Remove your saved monthly overflow cap; team standing and billing limits still apply.",
	"sparkwing pipeline show --secrets":                        "Print only the secrets the pipeline declares, each marked required or optional.",
	"sparkwing pipeline show --show-withheld":                  "Print planning output and errors withheld because a pipeline failed discovery to stderr, masked by known secrets. The failed pipeline's own secret defaults are unknown and print unmasked, so run it only where that output stays private, never in CI logs.",
	"sparkwing pipeline lint --dir":                            "Analyze Go pipeline source in this directory instead of .sparkwing/jobs, or .sparkwing when there is no jobs directory.",
	"sparkwing pipeline lint --rules":                          "Print the lint rules with what each forbids and why, without analyzing any source.",
	"sparkwing pipeline new --hidden":                          "Mark the new pipeline hidden in sparkwing.yaml so pipeline list omits it unless --all is given.",
	"sparkwing pipeline new --on":                              "Trigger events to declare, comma separated, replacing the shape's default trigger; manual declares no trigger.",
	"sparkwing pipeline new --short":                           "One-line description to write into the generated pipeline source instead of a placeholder.",
	"sparkwing pipeline new --template":                        "Go shape to scaffold, minimal by default; merge-queue creates a serial landing pipeline. typescript and merge-queue-typescript create TypeScript pipelines and write .sparkwing/package-lock.json with npm, which must be on PATH.",
	"sparkwing login --controller":                             "Controller URL to sign in to; defaults to the URL saved in --profile.",
	"sparkwing login --profile":                                "Profile to save the token in; defaults to the controller host.",
	"sparkwing login --machine":                                "Name the approval page shows for this machine; defaults to the host name.",
	"sparkwing login --team":                                   "Team this machine may join. Defaults to the saved profile token's team. An approver from another team is refused.",
	"sparkwing login --scope":                                  "Grants to ask for; defaults to every run and log grant your role holds.",
	"sparkwing daemon stop --force":                            "Abandon held work and stop the local runner immediately.",
	"sparkwing daemon restart --force":                         "Restart the installed controller even when it already runs this CLI's version.",
	"sparkwing update --force":                                 "Install a version older than the installed CLI.",
	"sparkwing runners add --force":                            "Replace the runner section already in the config file. The old token stays live until you revoke it.",
	"sparkwing login --force":                                  "Point an existing profile at a different controller.",
	"sparkwing profiles add --profile":                         "Name for this saved connection; defaults to the controller host.",
	"sparkwing profiles add --force":                           "Replace a saved profile with the same name.",
	"sparkwing pipeline plan --dry-run":                        "Preview dry-run behavior without calling step bodies. The default preview shows decisions such as would_dry_run. The graph shows the body mode each step would use if reached. SkipIf stays unresolved until execution.",
	"sparkwing pipeline plan --start-at":                       "Preview the run as if it started at this step, marking steps that are neither this step nor downstream of it as skipped.",
	"sparkwing pipeline plan --stop-at":                        "Preview the run as if it stopped after this step, marking steps that are neither this step nor upstream of it as skipped.",
	"sparkwing pipeline sparks add --source":                   "Go module path of the spark library to add to the project's spark list.",
	"sparkwing pipeline sparks add --spark":                    "Name to record for the library, the last element of --source by default.",
	"sparkwing pipeline sparks add --version":                  "Version of the library to declare, latest by default.",
	"sparkwing pipeline sparks catalog --library":              "Full Go module path of the library whose blocks to list, sparks-core by default, at the version the project declares or latest.",
	"sparkwing pipeline sparks list --no-resolve":              "Show declared versions only, skipping the module lookup that resolves each to a concrete version.",
	"sparkwing pipeline sparks delete --spark":                 "Name or source module path of the library to remove from the project's spark list.",
	"sparkwing pipeline trigger --detach":                      "Return once the controller accepts the run instead of following its logs to the end; refused with --runner here.",
	"sparkwing pipeline trigger --pipeline-ref":                "Git revision to load the pipeline definitions from when it differs from the revision being run; it must match any source pin in the repository's configuration.",
	"sparkwing pipeline trigger --reason":                      "Text the run records to explain why it ran in this CLI; required with --runner here and refused with any other runner.",
	"sparkwing pipeline trigger --ref":                         "Git revision of this checkout to run, resolved locally, HEAD by default.",
	"sparkwing pipeline trigger --resume":                      "Host an interrupted --runner here run again in this CLI, using the credential this machine saved and the run's original pipeline and arguments.",
	"sparkwing pipeline trigger --runner":                      "Where the run executes: here in this CLI, cloud on Sparkwing Cloud, a self-hosted runner by name, or matching self-hosted runners with label=<label>; without it, the team's routing decides.",
	"sparkwing pipeline trigger --trusted":                     "Run HEAD on this machine's own runner so a gate pass can count for CI (sw.FromProvenRunAtCommit); refused unless that runner is enrolled against the profile's controller and scoped to repositories, the checkout is clean and HEAD is the head of the same branch on origin. Submits no environment, and refuses --runner, --working-tree, --ref and --pipeline-ref. The controller still decides whether the pass counts.",
	"sparkwing pipeline trigger --working-tree":                "Run an uploaded snapshot of this checkout, with uncommitted edits, deletions and untracked files that .gitignore does not exclude, instead of a pushed commit; the upload is refused if it holds secret-shaped files or values, submodules, unsafe symlinks, more than 100,000 files or more than 500 MiB.",
	"sparkwing pools allow --branch":                           "Branch name patterns the rule admits, with * and ? wildcards that do not cross a slash; omitted, every ref of the repositories qualifies, tags included.",
	"sparkwing pools allow --repo":                             "GitHub repositories the rule admits, as owner/name; each must be reachable through the team's GitHub App, and naming one grants nothing on its own.",
	"sparkwing pools allow --route":                            "Also keep runs from the matching repositories and branches that select no runner on this pool's self-hosted runners instead of Sparkwing Cloud.",
	"sparkwing pools allow --source":                           "Admit only runs that a GitHub App webhook delivery started; omitted, schedules whose commit the GitHub App resolved also qualify, while runs proved by GitHub Actions or fetched by the controller never do.",
	"sparkwing pools disallow --rule":                          "ID of the pool rule to delete, as pools list shows it.",
	"sparkwing queue list --group":                             "Show only this concurrency group's capacity, lease holders and waiting runs instead of the whole queue.",
	"sparkwing queue priority --set":                           "Set an integer priority or use front or back for a value above or below the other waiting runs. Unavailable with --profile.",
	"sparkwing repos list --checkouts":                         "List each registered local checkout with its status instead of the per-repository version summary.",
	"sparkwing repos list --pipelines":                         "With --checkouts, include each checkout's pipeline names, on by default and turned off with --pipelines=false; refused without --checkouts.",
	"sparkwing repos update --all-repos":                       "Update every registered repository instead of only the current one; requires --yes unless --dry-run is given.",
	"sparkwing repos update --in-place":                        "Bump the current checkout's SDK pin directly, skipping the before and after plan comparison and the commit.",
	"sparkwing repos update --verify":                          "After the bump, run pre-commit run --all-files and treat a failure as a broken update; refused with --in-place.",
	"sparkwing repos update --version":                         "SDK release tag to move repositories to, latest by default.",
	"sparkwing runners add --config":                           "Machine config file to write the runner section into, the standard Sparkwing config file by default.",
	"sparkwing runners add --label":                            "Labels this runner advertises, matched against the labels jobs ask for or prefer.",
	"sparkwing runners add --max-concurrent":                   "Most jobs this runner works on at once, written to its config. A job waiting in `RunAndAwait` does not count until its child finishes, so a one-slot runner can run the child.",
	"sparkwing runners add --no-service":                       "Write the runner config and credential without installing or starting the runner service.",
	"sparkwing runners add --repos":                            "Repository patterns this runner takes jobs for; a job on a runner serving several repositories can claim the others' jobs and their secrets, so scope it to repositories that trust each other. Its passes count for CI, and every process running as the service's OS user can forge one, so scope a workstation only for people the team would let bypass the required gate check.",
	"sparkwing runners add --reserved-for":                     "Reserved pools this shared runner holds, which lets a --launcher runner take work and secrets restricted to those pools; a persistent runner holding a pool that a reserved secret names takes no work, and it requires team administration.",
	"sparkwing runners add --trust":                            "Which runs this shared runner takes within its --repos scope, which already admits only repository-proven work: verified-default takes only verified default-branch work (signed pushes to the default branch and unmodified fires of admin-armed default-branch schedules), and any takes every proven run; a runner holding a pool with a reserved secret, or a verified-default runner with any pool, takes nothing unless enrolled with --launcher, and unset such a launcher takes only verified default-branch work.",
	"sparkwing runners list --quiet":                           "Print only runner names.",
	"sparkwing runners pause --config":                         "Machine config file holding the enrolled runner section, the standard Sparkwing config file by default.",
	"sparkwing runners resume --config":                        "Machine config file holding the enrolled runner section, the standard Sparkwing config file by default.",
	"sparkwing runners delete --config":                        "Machine config file holding the runner section to remove, the standard Sparkwing config file by default.",
	"sparkwing runners delete --no-service":                    "Revoke the runner credential without stopping the installed runner service.",
	"sparkwing runs annotations add --message":                 "Text of the info-level annotation to attach to the job, or to the step named by --step.",
	"sparkwing runs annotations list --steps":                  "Also list annotations recorded on the run's steps, not only those on its jobs; --step implies this.",
	"sparkwing runs approvals approve --comment":               "Comment recorded with the approval.",
	"sparkwing runs approvals deny --comment":                  "Comment recorded with the denial.",
	"sparkwing runs artifacts --job":                           "List only this job's files; required for a download.",
	"sparkwing runs artifacts --path":                          "Exact path in the committed manifest to download; requires --job and --dest.",
	"sparkwing runs artifacts --dest":                          "Write the verified file to this new destination; its parent directory must exist.",
	"sparkwing runs grep --branch":                             "Search only runs on this exact branch name; several names match any of them, and a ! prefix excludes a branch.",
	"sparkwing runs grep --grep":                               "Show only log lines matching this text. Required.",
	"sparkwing runs grep --limit":                              "Maximum number of runs searched per page, 50 by default and at least one. Continue with --cursor when more exist.",
	"sparkwing runs grep --max-matches":                        "Most matching lines returned from each job or owner log, 5 by default; zero removes the cap.",
	"sparkwing runs grep --quiet":                              "Print each matching run ID once instead of the matching lines.",
	"sparkwing runs grep --sha":                                "Search only runs whose commit SHA starts with this prefix, ignoring case; prefix with ! to exclude.",
	"sparkwing runs grep --since":                              "Search only runs that started within this lookback, such as 24h, 7d or 2w; 0 sets no bound, and the later of --since and --started-after wins. With --run, search only lines within it.",
	"sparkwing runs grep --started-after":                      "Search only runs that started at or after this time: today, yesterday, a lookback such as 7d, YYYY-MM-DD, YYYY-MM-DD HH:MM:SS or RFC 3339, in local time.",
	"sparkwing runs grep --started-before":                     "Search only runs that started at or before this time, in the same formats as --started-after.",
	"sparkwing runs grep --status":                             "Search only runs whose status matches exactly; prefix with ! to exclude a status.",
	"sparkwing runs list --branch":                             "List only runs on this exact branch name; several names match any of them, and a ! prefix excludes a branch.",
	"sparkwing runs list --by-pipeline":                        "Print one row per pipeline with run and failure totals, the last run and recent statuses, read across every matching page.",
	"sparkwing runs list --error":                              "List only runs whose recorded failure text, from run failures, job details and attempt failure reasons, contains this text, ignoring case.",
	"sparkwing runs list --finished-after":                     "List only runs that finished at or after this time, in the same formats as --started-after; unfinished runs are left out.",
	"sparkwing runs list --finished-before":                    "List only runs that finished at or before this time, in the same formats as --started-after; unfinished runs are left out.",
	"sparkwing runs list --group-by":                           "Group the failed runs on this page by run, job or step, with counts and a sample error; requires --status failed and cannot be used with --by-pipeline.",
	"sparkwing runs list --quiet":                              "Print only run IDs, or only pipeline names or group keys with --by-pipeline or --group-by.",
	"sparkwing runs list --root-only":                          "List only top-level runs, leaving out runs started by another run.",
	"sparkwing runs list --sha":                                "List only runs whose commit SHA starts with this prefix, ignoring case; prefix with ! to exclude.",
	"sparkwing runs list --since":                              "List only runs that started within this lookback, such as 24h, 7d or 2w; 0 sets no bound, and the later of --since and --started-after wins.",
	"sparkwing runs list --sparkline":                          "Number of recent statuses kept for each pipeline with --by-pipeline, 30 by default.",
	"sparkwing runs list --started-after":                      "List only runs that started at or after this time: today, yesterday, a lookback such as 7d, YYYY-MM-DD, YYYY-MM-DD HH:MM:SS or RFC 3339, in local time.",
	"sparkwing runs list --started-before":                     "List only runs that started at or before this time, in the same formats as --started-after.",
	"sparkwing runs list --status":                             "List only runs whose status matches exactly; prefix with ! to exclude a status.",
	"sparkwing runs list --style":                              "Characters used to draw the recent-status sparkline in pretty --by-pipeline output, ascii by default.",
	"sparkwing runs list --wait":                               "Poll every 2 seconds until at least one matching run exists, exiting 3 if --wait-timeout passes first.",
	"sparkwing runs list --wait-timeout":                       "How long --wait polls before giving up, as a Go duration such as 30s or 5m, 2m by default; ignored without --wait.",
	"sparkwing runs logs --events-only":                        "Print only lifecycle events, leaving out log output.",
	"sparkwing runs logs --head":                               "Print only the first N lines of each job or owner log; cannot be combined with --tail.",
	"sparkwing runs logs --lines":                              "Print only lines A through B, inclusive and counted from 1, of each job or owner log.",
	"sparkwing runs logs --run":                                "Run ID or per-team run number. Required.",
	"sparkwing runs logs --no-events":                          "Print only log output, leaving out lifecycle events.",
	"sparkwing runs logs --since":                              "Print only lines and events within this lookback, such as 10m or 2d, keeping lines without a timestamp.",
	"sparkwing runs logs --tail":                               "Print only the last N lines of each job or owner log; by default every line is printed.",
	"sparkwing runs logs --tree":                               "Also include logs from the runs this run started, and from the runs those started.",
	"sparkwing runs prune --older-than":                        "Delete every finished run that started longer ago than this, such as 72h, 30d or 4w; cannot be combined with --run.",
	"sparkwing runs retry --all-jobs":                          "Start a new run that runs every job of the source run's plan again.",
	"sparkwing runs retry --failed":                            "Start a new run that reuses the source run's successful jobs and runs the rest again.",
	"sparkwing runs retry --reason":                            "Why the retry should pass, such as \"flake: DNS timeout in TestX\" or \"fixed X in commit Y\"; recorded on the new run and required when an agent retries.",
	"sparkwing runs retry --agent":                             "Coding agent requesting the retry, such as claude-code:land-agent; an agent must give --reason, and none records no agent.",
	"sparkwing runs stats --all-pipelines":                     "Apply --reset to every pipeline; requires --reset and --yes.",
	"sparkwing runs stats --reset":                             "Clear learned sizing for --pipeline or --all-pipelines while keeping resource pins; the controller has no route for this yet, so it fails with policy_missing and changes nothing.",
	"sparkwing runs stats --since":                             "Count only top-level runs that started within this lookback, such as 7d or 2w; by default every run counts.",
	"sparkwing runs stats --sizing":                            "Show the controller's learned resource sizing for each job instead of run statistics.",
	"sparkwing runs timing --job":                              "Report only these jobs in the job, wait and failure sections; run-level phases still cover every job.",
	"sparkwing runs timing --last":                             "Number of finished runs to read, newest first, 20 by default.",
	"sparkwing runs timing --top":                              "Most jobs and most failure groups to show, 20 by default; the page record and text say how many were left out.",
	"sparkwing runs status --exit-zero":                        "Exit 0 when the run ended failed or cancelled; invalid usage and incomplete observations still exit nonzero.",
	"sparkwing runs status --poll":                             "Time between checks of the run with --follow, as a Go duration, 3s by default.",
	"sparkwing runs status --steps":                            "Include every recorded step in summary and tree output, not only the failing steps summary shows by default.",
	"sparkwing runs status --timeout":                          "With --follow, stop after this Go duration, such as 30m, and exit 3 if the run has not ended; refused without --follow.",
	"sparkwing runs status --view":                             "Which view of the run to print, summary by default.",
	"sparkwing runs status --width":                            "Width in characters of the timeline view's bars, 60 by default.",
	"sparkwing schedules install --all-repos":                  "Install local schedules for every registered repository instead of only the current one; cannot be combined with --profile or --schedule.",
	"sparkwing schedules install --no-prove":                   "Arm local schedules without compiling their pipelines first, which also leaves them unpinned; ignored with --profile.",
	"sparkwing schedules install --no-timer":                   "Skip installing the native timer that fires local schedules; ignored with --profile.",
	"sparkwing schedules install --unpinned":                   "Arm schedules to compile the checkout on every fire instead of pinning a proved binary; with --profile, follow the checked-out branch.",
	"sparkwing schedules list --next":                          "List the next N fire times across all schedules instead of the schedule table.",
	"sparkwing schedules list --timer":                         "Report the health of the schedule timer instead of listing schedules, exiting with failure when it is unhealthy.",
	"sparkwing schedules set --arg":                            "Replace the schedule's pipeline arguments with these KEY=VALUE pairs; a single empty value replaces them with none.",
	"sparkwing schedules set --catch-up":                       "Override how long after its due time a late fire may still run, from 2m to 24h; 0s turns catch-up off.",
	"sparkwing schedules set --cron":                           "Override the schedule's cron expression.",
	"sparkwing schedules set --overlap":                        "Override what happens when a fire comes due while the previous scheduled run is still running.",
	"sparkwing schedules set --pin":                            "Pin a local schedule to a freshly compiled binary of its checkout, so later checkout changes do not affect its runs; must be used alone.",
	"sparkwing schedules set --reset":                          "Drop every override so the repository's declared schedule applies again; must be used alone.",
	"sparkwing schedules set --tz":                             "Override the schedule's time zone with an IANA zone name; an empty value selects the default zone.",
	"sparkwing schedules set --unpin":                          "Let a local schedule compile its checkout on every fire instead of running a pinned binary; must be used alone.",
	"sparkwing schedules show --fires":                         "Number of recent fires to include in the detail, 10 by default.",
	"sparkwing schedules show --next":                          "Print the next N fire times for each selected schedule instead of its detail.",
	"sparkwing schedules uninstall --all-repos":                "Remove every local schedule on this host from all repositories, then remove the timer when none remain.",
	"sparkwing secrets set --file":                             secretsSetFileDescription,
	"sparkwing secrets set --only-on":                          "Release the secret only to jobs placed on this reserved runner pool, never to here machines; omitted when replacing a secret, its existing pool restriction is kept.",
	"sparkwing secrets set --shared":                           secretsSetSharedDescription,
	"sparkwing secrets set --value":                            "Secret value given on the command line, where it is visible in shell history and the process list; prefer --file or standard input.",
	"sparkwing team settings set --claim-ranking":              "Comma-separated tiers, best first, that take runs selecting no runner; a tier left out takes none of them, none means first come among every tier, and default restores the standard ranking.",
	"sparkwing team settings set --high-trust":                 "Let verified runs on trusted hosts that outlive their jobs (runners and team launchers scoped to repositories) write the shared verified cache; hosts that take asserted work never do, since an earlier job on the same host could tamper with what they archive.",
	"sparkwing team settings set --members-can-add-machines":   "Whether members without administration may enroll their own personal machines; false also ends personal machines such members already enrolled, and true does not revive them.",
	"sparkwing tokens create --allow-team-admin":               tokensCreateAllowTeamAdminDescription,
	"sparkwing tokens create --principal":                      "Not used for member tokens, which always belong to the signed-in account that mints them; the value is ignored.",
	"sparkwing tokens create --ttl":                            "Lifetime of the new token in whole seconds or a duration such as 7d; omitted or zero gives it the remaining lifetime of the token that mints it, which it can never outlive.",
	"sparkwing tokens create --type":                           "Kind of token to create, member by default; runners get credentials from runners add instead.",
	"sparkwing tokens list --include-revoked":                  "Also list tokens that have been revoked.",
	"sparkwing tokens list --type":                             "List only tokens of this kind.",
	"sparkwing tokens rotate --grace":                          "How long the old token keeps working after rotation, in whole seconds or a duration, 24h by default; zero revokes it at once.",
	"sparkwing tokens rotate --ttl":                            "Lifetime of the replacement token in whole seconds or a duration; omitted or zero keeps the old token's remaining lifetime.",
	"sparkwing update --override-hold":                         "Allow the update to go past the operator's version hold.",
	"sparkwing update --version":                               "CLI release tag to install instead of the latest release.",
	"sparkwing pipeline upgrade --version":                     "SDK release tag to pin the repository to instead of the latest permitted release.",
	"sparkwing version --changelog":                            "Print the embedded changelog entry for this CLI version instead of the version report.",
	"sparkwing version --offline":                              "Skip the network check for the latest release and report only local version information.",
	"sparkwing version hold --clear":                           "Remove the machine-wide version hold.",
	"sparkwing version hold --set":                             "Set a machine-wide version ceiling, as vMAJOR.MINOR or vMAJOR.MINOR.PATCH, that sparkwing update will not pass without --override-hold.",
	"sparkwing wingd run --budget":                             "Accepted by the parser, but the foreground controller refuses to start when it is given.",
	"sparkwing wingd run --headroom":                           "Accepted by the parser, but the foreground controller refuses to start when it is given.",
	"sparkwing wingd run --standalone-reason":                  "Accepted when nonempty but has no effect on the foreground controller.",
	"sparkwing wingd run --state-db":                           "Accepted by the parser, but the foreground controller refuses to start when it is given.",
	"sparkwing wingd run --version":                            "Expected version of the executing CLI. A mismatch prevents the controller from starting.",
	"sparkwing-controller admin freeze --operator":             "Your operator account ID, recorded as the actor.",
	"sparkwing-controller admin freeze --reason":               "Why you are freezing the team, up to 500 characters; audit rows leave it out.",
	"sparkwing-controller admin freeze --team":                 "Slug of the team to freeze.",
	"sparkwing-controller admin runner-labels --clear":         "Remove every allowed label from the enrolled runner.",
	"sparkwing-controller admin runner-labels --label":         "Replace the runner's complete allowed label set with these labels.",
	"sparkwing-controller admin runner-labels --operator":      "Your existing team administrator account ID, recorded as the actor.",
	"sparkwing-controller admin runner-labels --reason":        "Why you are inspecting or changing runner labels, up to 500 characters; audit rows leave it out.",
	"sparkwing-controller admin runner-labels --runner":        "Enrolled machine name whose allowed labels to inspect or replace.",
	"sparkwing-controller admin runner-labels --team":          "Slug of the team you administer.",
	"sparkwing-controller admin session --operator":            "Your existing team administrator account ID, recorded as the actor and used as the session owner.",
	"sparkwing-controller admin session --reason":              "Why you need an account session, up to 500 characters; audit rows leave it out.",
	"sparkwing-controller admin session --team":                "Slug of the team you administer.",
	"sparkwing-controller admin unfreeze --hold":               "Release only this hold, as the team's holds name it, a payment dispute's included; omitted, release the holds the console and this command placed.",
	"sparkwing-controller admin unfreeze --operator":           "Your operator account ID, recorded as the actor.",
	"sparkwing-controller admin unfreeze --reason":             "Why you are unfreezing the team, up to 500 characters; audit rows leave it out.",
	"sparkwing-controller admin unfreeze --team":               "Slug of the team to unfreeze.",
	"sparkwing-runner launch --cpu-ceiling":                    "Largest CPU request, as a Kubernetes quantity, one Job may receive; larger awards are refused.",
	"sparkwing-runner launch --credentials-dir":                "Directory holding the launcher's agent-token file, which is re-read for each controller request and never passed into a Job.",
	"sparkwing-runner launch --docker-image":                   "Docker-in-Docker sidecar image, pinned by sha256 digest, that each Job runs beside its workload.",
	"sparkwing-runner launch --idle-grace":                     "How long a used Cloud node may sit unreserved before the launcher retires it, 60s by default; at least --poll plus 30s.",
	"sparkwing-runner launch --image":                          "sparkwing-runner container image, pinned by sha256 digest, that each Job uses to fetch source and run.",
	"sparkwing-runner launch --memory-ceiling":                 "Largest memory request, as a Kubernetes quantity, one Job may receive; larger awards are refused.",
	"sparkwing-runner launch --namespace":                      "Kubernetes namespace where Cloud Jobs are created, sparkwing-jobs by default.",
	"sparkwing-runner launch --poll":                           "How long the launcher waits between claim attempts, 5s by default.",
	"sparkwing-runner run-node --bootstrap-file":               "Path to the private award file the launcher mounted into the Job, read once and exchanged for the job's controller access.",
	"sparkwing-runner run-node --generation":                   "Claim generation of the Cloud award; it must match the award in the bootstrap file or the command refuses to run.",
	"sparkwing-runner run-node --module-cache":                 "Absolute path used as GOMODCACHE for the job's tools, replacing any inherited value.",
	"sparkwing-runner start --config":                          "Machine config file whose runner section configures this runner, the standard Sparkwing config file or SPARKWING_CONFIG by default.",
	"sparkwing-runner start --repos":                           "Repository patterns such as github.com/acme/* that replace runner.repos from the config; the runner runs work whose sealed source remote matches, including uploaded working trees that record a matching remote, and refuses all other work.",
	"sparkwing-runner version --offline":                       "Has no effect, because the runner version report never contacts the network.",
	"sparkwing-runner warm --also-claim-triggers":              "Claim trigger and plan work, on by default; pass --also-claim-triggers=false to run only jobs.",
	"sparkwing-runner warm --claim-jobs":                       "Claim job work, on by default; pass --claim-jobs=false to run only triggers.",
	"sparkwing-runner warm --controller":                       "Controller URL to claim work from; required.",
	"sparkwing-runner warm --credentials-dir":                  "Directory whose agent-token file authenticates this runner to the controller; required unless --github-actions is set.",
	"sparkwing-runner warm --github-actions":                   "Exchange this workflow's GitHub Actions identity, for the team named by --team, for short-lived access to only the pushed repository, ref and commit.",
	"sparkwing-runner warm --idle-exit":                        "Exit after holding no work for this long; by default the runner never exits for being idle.",
	"sparkwing-runner warm --label":                            "Labels this runner offers when claiming, matched against the labels work asks for; work that asks for no label can still reach it.",
	"sparkwing-runner warm --local-admission":                  "Make each job also wait for capacity from this machine's running Sparkwing daemon, so local runs and runner work share the machine; a job fails if no daemon is running.",
	"sparkwing-runner warm --max-claims-before-restart":        "Stop claiming after this many claims, finish held work and exit so a supervisor restarts the runner; zero means no limit.",
	"sparkwing-runner warm --max-concurrent":                   "Most jobs this runner holds at once, 1 by default.",
	"sparkwing-runner warm --metrics-addr":                     "TCP address to serve Prometheus /metrics and /healthz on; unset runs no metrics server.",
	"sparkwing-runner warm --poll":                             "How long the runner waits between claim attempts, 500ms by default.",
	"sparkwing-runner warm --repos":                            "Repository patterns such as github.com/acme/* whose sealed source remote this runner will run, including uploaded working trees that record a matching remote; work from any other repository is refused, and an empty list refuses everything.",
	"sparkwing-runner warm --submit-env-allow":                 "Requester-submitted environment variable names, exact or ending in _*, that jobs from other machines may receive; others are dropped, none pass by default, and variables this host sets keep the host's value.",
	"sparkwing-runner warm --team":                             "Team whose GitHub Actions registration --github-actions exchanges against; required with --github-actions and ignored without it.",
	"sparkwing run --cache-from":                               "Read authorized cache entries from the named controller profile; empty disables the machine default.",
	"sparkwing run --no-memo":                                  "Execute jobs without reusing memoized results.",
	"sparkwing run --allow-risk":                               "Authorize the listed pipeline risks. A run narrowed with --only, --start-at or --stop-at needs only the risks of the steps it selects.",
	"sparkwing run --commit":                                   "Build and run the exact commit while keeping --ref as the run’s ref.",
	"sparkwing run --ref":                                      "Build the pipeline and run against this Git ref.",
	"sparkwing run --pipeline-ref":                             "Load the pipeline from this Git ref.",
	"sparkwing run --pause-before":                             "Pause before the selected job.",
	"sparkwing run --pause-after":                              "Pause after the selected job.",
	"sparkwing run --pause-on-failure":                         "Keep failed jobs paused for inspection.",
	"sparkwing run --detach":                                   "Submit work to the local controller and return before it finishes.",
	"sparkwing run --idempotency-key":                          "Deduplicate detached submissions using this key.",
	"sparkwing run --request-id":                               "Request identifier for a detached submission.",
	"sparkwing run --verbose":                                  "Include detailed run output.",
	"sparkwing run --start-at":                                 "Start execution at the selected step.",
	"sparkwing run --stop-at":                                  "Stop execution after the selected step.",
	"sparkwing run --only":                                     "Select jobs matching this pattern.",
	"sparkwing run --priority":                                 "Scheduling priority for this run.",
	"sparkwing run --no-update":                                "Skip automatic updates for this invocation.",
	"sparkwing run --no-bincache":                              "Build without reusing the local pipeline binary cache.",
	"sparkwing run --hash-all-files":                           "Include all files when computing the local binary cache key.",
	"sparkwing run --allow-unadmitted":                         "Use an exclusive in-process local controller for CI admission.",
	"sparkwing run --dry-run":                                  "Preview using declared dry-run bodies and steps marked safe.",
	"sparkwing run --index":                                    "Capture a Git index for local staged-content checks.",
	"sparkwing run --run-handle-file":                          "Write the submitted run handle to this file once at intake; it names the run and does not track its status.",
}

// #nosec G101 -- This is public CLI help text, not a credential value.
const tokenFlagDescription = "Token identifier or prefix."

var flagDescriptions = map[string]string{
	"profile":     "Controller connection profile from your config. Without it, or with --profile=, the command uses the local controller.",
	"repo":        "Repository identity as owner/name. Naming a repository grants no access.",
	"checkout":    "Path to a local checkout.",
	"run":         "Run ID or per-team run number.",
	"search":      "Text to match against record names and summaries; log text is not searched.",
	"grep":        "Show only log lines matching this text.",
	"limit":       "Maximum number of records to print, at least one.",
	"follow":      "Keep streaming until the observed work finishes.",
	"all":         "Include entries that are hidden by default.",
	"dry-run":     "Show what would change without changing anything.",
	"yes":         "Confirm a destructive change without prompting.",
	"pipeline":    "Pipeline name.",
	"job":         "Job within the selected run.",
	"step":        "Step within the selected job.",
	"schedule":    "Schedule name.",
	"secret":      "Secret name.",
	"variable":    "Store an unmasked variable instead of a secret.",
	"runner":      "Runner name or selection.",
	"pool":        "Runner pool name.",
	"token":       tokenFlagDescription,
	"format":      "Artifact format; markdown exports the full command reference.",
	"split-dir":   "Directory for one generated Markdown page per command family.",
	"path":        "Path to select.",
	"cursor":      "Continue from next_cursor using the same filters.",
	"shell":       "Shell for completion output.",
	"section":     "First line of the documentation section.",
	"topic":       "Documentation topic.",
	"body":        "Include document bodies in search results.",
	"full":        "Read the full documentation topic.",
	"publish":     "Copy this local run's results to the named controller profile.",
	"agent":       "Coding agent starting this run, such as claude-code:land-agent; none records no agent. Display-only.",
	"controller":  "Controller URL for this connection profile.",
	"token-stdin": "Read the controller credential from standard input.",
	"scope":       "Credential scope.",
	"no-probe":    "Skip checking the controller connection.",
	"keep-token":  "Remove only the local connection, without revoking its token at the controller.",
}

// #nosec G101 -- This is public CLI help text, not a credential value.
const operatorSecretsRotateSynopsis = "Reseal every stored secret and key under the current key"

// #nosec G101 -- This is public CLI help text, not a credential value.
const operatorTokensRevokeSynopsis = "Revoke a deployment service credential"

// #nosec G101 -- This is public CLI help text, not a credential value.
const operatorTokensRotateSynopsis = "Rotate a deployment service credential"

// #nosec G101 -- This is public CLI help text, not a credential value.
const secretsRotateSynopsis = "Re-encrypt every stored secret under the current key"

// #nosec G101 -- This is public CLI help text, not a credential value.
const secretsSetSynopsis = "Store (or replace) a secret value"

// #nosec G101 -- This is public CLI help text, not a credential value.
const tokensCreateSynopsis = "Mint a new API token"

// #nosec G101 -- This is public CLI help text, not a credential value.
const tokensListSynopsis = "List token prefixes + metadata"

// #nosec G101 -- This is public CLI help text, not a credential value.
const tokensRevokeSynopsis = "Mark a token revoked"

// #nosec G101 -- This is public CLI help text, not a credential value.
const tokensSynopsis = "Manage team credentials"

var commandSynopses = map[string]string{
	"sparkwing operator teams":                      "Create teams and renew their administrators under operator authority",
	"sparkwing operator teams show":                 "Show a team and its protected node label",
	"sparkwing operator teams create":               "Create a team and issue its first administrator credential",
	"sparkwing operator teams reissue-admin":        "Issue a fresh administrator credential for a team nobody signs in to",
	"sparkwing":                                     "Run and inspect pipelines",
	"sparkwing __complete":                          "Print completion candidates for the shell scripts",
	"sparkwing __runner-account-write":              "Write a dedicated runner account's config (runs as that account)",
	"sparkwing __runner-account-pause":              "Pause or resume a dedicated runner account's runner (runs as that account)",
	"sparkwing __runner-account-read":               "Read a dedicated runner account's enrollment (runs as that account)",
	"sparkwing __tick":                              "Evaluate every armed schedule once (the OS timer's entry point)",
	"sparkwing cache":                               "Inspect or trim the compiled pipeline binary cache",
	"sparkwing cache explain":                       "Show this repository's pipeline binary cache key and its inputs",
	"sparkwing cache status":                        "Print cache dir, size, ceilings, and recent entries",
	"sparkwing cache prune":                         "Prune oldest cached binaries down to the ceilings",
	"sparkwing cache warm":                          "Prepare the local pipeline cache and dependencies",
	"sparkwing commands":                            "Search the command index or export the CLI reference",
	"sparkwing completion":                          "Emit a shell completion script",
	"sparkwing daemon":                              "Inspect and manage the local controller",
	"sparkwing daemon events":                       "Read retained local controller events",
	"sparkwing daemon install":                      "Install the local controller as a login service",
	"sparkwing daemon profile":                      "Capture a runtime profile of the local controller",
	"sparkwing daemon restart":                      "Restart an answering local controller",
	"sparkwing daemon start":                        "Start the local controller",
	"sparkwing daemon status":                       "Report local controller status",
	"sparkwing daemon stop":                         "Stop the local controller",
	"sparkwing daemon uninstall":                    "Remove the controller login service",
	"sparkwing dashboard":                           "Manage the local dashboard",
	"sparkwing dashboard logs":                      "Read a bounded dashboard log tail",
	"sparkwing dashboard open":                      "Print a one-time sign-in link for the local dashboard",
	"sparkwing dashboard status":                    "Report whether the controller runs and where the dashboard serves",
	"sparkwing debug":                               "Interactive debugging for pipeline runs",
	"sparkwing debug attach":                        "Attach to a running Kubernetes target (Cloud jobs unsupported)",
	"sparkwing debug show":                          "Inspect public job, executor and pause diagnostics",
	"sparkwing debug resume":                        "Resume a paused job",
	"sparkwing docs":                                "Embedded user docs (offline)",
	"sparkwing docs list":                           "Enumerate every doc topic",
	"sparkwing docs migrations":                     "Per-version migration guides (agent-friendly)",
	"sparkwing docs read":                           "Read one document",
	"sparkwing docs search":                         "Find the section that answers a question",
	"sparkwing doctor":                              "Inspect local controller and machine diagnostics",
	"sparkwing examples":                            "Read complete example pipelines",
	"sparkwing info":                                "Describe Sparkwing and the selected project",
	"sparkwing login":                               "Sign in through the browser and save a CLI token",
	"sparkwing operator":                            "Manage deployment operations",
	"sparkwing operator warm-capacity":              "Manage warm Cloud capacity per hardware class",
	"sparkwing operator warm-capacity show":         "Show warm capacity policies and start-time metrics",
	"sparkwing operator warm-capacity set":          "Set Off, Manual or Auto warm capacity for one class",
	"sparkwing operator limits":                     "Manage deployment operational ceilings",
	"sparkwing operator limits set":                 "Set a deployment operational ceiling",
	"sparkwing operator limits show":                "Print every compute guard and visible runner usage",
	"sparkwing operator object-store":               "Manage storage settings and object-store request budgets",
	"sparkwing operator object-store show-settings": "Show the controller's storage settings",
	"sparkwing operator object-store set-retention": "Set run and node metric retention",
	"sparkwing operator object-store reset-breaker": "Clear a tripped object-store budget or ceiling freeze",
	"sparkwing operator object-store status":        "Show the controller's object-store request budget",
	"sparkwing operator secrets":                    "Maintain the controller's sealed values",
	"sparkwing operator secrets rotate":             operatorSecretsRotateSynopsis,
	"sparkwing operator tokens":                     "Manage deployment service credentials",
	"sparkwing operator tokens create":              "Issue a deployment service credential",
	"sparkwing operator tokens list":                "List deployment service credentials",
	"sparkwing operator tokens revoke":              operatorTokensRevokeSynopsis,
	"sparkwing operator tokens rotate":              operatorTokensRotateSynopsis,
	"sparkwing pipeline":                            "This repo's pipelines",
	"sparkwing pipeline show":                       "Print one pipeline's full metadata",
	"sparkwing pipeline hooks":                      "Install / uninstall git pre-commit + pre-push + post-commit hooks",
	"sparkwing pipeline hooks install":              "Install pre-commit / pre-push / post-commit git hooks from sparkwing.yaml triggers",
	"sparkwing pipeline hooks status":               "Report declared, installed, and missing sparkwing hooks",
	"sparkwing pipeline hooks uninstall":            "Remove sparkwing-managed git hooks",
	"sparkwing pipeline lint":                       "Check Go pipeline source for idiomatic anti-patterns; report TypeScript lint as unsupported",
	"sparkwing pipeline list":                       "Enumerate every pipeline with metadata",
	"sparkwing pipeline new":                        "Scaffold a new Go or TypeScript pipeline",
	"sparkwing pipeline plan":                       "Preview a pipeline plan without dispatching jobs",
	"sparkwing pipeline sparks":                     "Manage sparks libraries declared in .sparkwing/sparkwing.yaml",
	"sparkwing pipeline sparks add":                 "Add a library to the sparks: block",
	"sparkwing pipeline sparks catalog":             "List the blocks a spark library offers",
	"sparkwing pipeline sparks inflate":             "Copy a spark library's source into this repo so you can edit it",
	"sparkwing pipeline sparks lint":                "Validate a spark.json library manifest",
	"sparkwing pipeline sparks list":                "Show declared sparks libraries and their resolved versions",
	"sparkwing pipeline sparks delete":              "Remove a library from the sparks: block",
	"sparkwing pipeline sparks update":              "Re-resolve every declared library",
	"sparkwing pipeline trigger":                    "Submit a pipeline run to a controller",
	"sparkwing overflow":                            "Manage your Cloud overflow allowance",
	"sparkwing billing":                             "Inspect the Cloud balance and standing, contact operators and set automatic refill",
	"sparkwing billing balance":                     "Show the team's prepaid credit balance",
	"sparkwing billing refill":                      "Show or change the team's automatic refill",
	"sparkwing billing standing":                    "Show the team's Cloud standing and latest tier request",
	"sparkwing billing request-tier":                "Contact operators for High standing, higher limits or larger payments",
	"sparkwing team":                                "Manage your team",
	"sparkwing account":                             "Manage your signed-in account",
	"sparkwing account delete":                      "Preview and delete your account and sole-member teams",
	"sparkwing team delete":                         "Delete the team and all of its data",
	"sparkwing team settings":                       "Manage team settings",
	"sparkwing team settings show":                  "Show the team's enrollment, claim ranking and child-run settings",
	"sparkwing team settings set":                   "Change the team's enrollment, claim ranking and child-run settings",
	"sparkwing overflow show":                       "Show your monthly overflow allowance and usage",
	"sparkwing overflow set":                        "Set or remove your monthly overflow cap",
	"sparkwing pools":                               "Manage team runner pools",
	"sparkwing pools allow":                         "Allow a repository and branch to use a pool",
	"sparkwing pools disallow":                      "Remove a pool access rule",
	"sparkwing pools list":                          "List runner pools",
	"sparkwing profiles":                            "Manage controller connection profiles",
	"sparkwing profiles add":                        "Add a controller connection profile",
	"sparkwing profiles list":                       "Print every registered profile",
	"sparkwing profiles delete":                     "Remove a controller connection profile",
	"sparkwing profiles set":                        "Update a profile's controller URL or token",
	"sparkwing profiles show":                       "Print one controller connection profile",
	"sparkwing queue":                               "Inspect queued work and scheduling priority",
	"sparkwing queue list":                          "List running and queued work with expected start and finish",
	"sparkwing queue priority":                      "Change the priority of queued work",
	"sparkwing repos":                               "The machine's fleet of sparkwing repos and their SDK pins",
	"sparkwing repos add":                           "Register a checkout",
	"sparkwing repos show":                          "Inspect repository versions, worktrees, and pipelines",
	"sparkwing repos list":                          "List the machine's fleet of sparkwing repos",
	"sparkwing repos prune":                         "Remove checkouts whose pipeline directory is gone",
	"sparkwing repos delete":                        "Remove a registered checkout",
	"sparkwing repos update":                        "Update repository SDK versions and compare pipeline plans",
	"sparkwing run":                                 "Invoke a pipeline",
	"sparkwing runners":                             "Manage runners",
	"sparkwing runners add":                         "Register a runner",
	"sparkwing runners list":                        "List runners and their capacity",
	"sparkwing runners pause":                       "Stop this machine's runner from claiming new work",
	"sparkwing runners resume":                      "Let this machine's paused runner claim work again",
	"sparkwing runners delete":                      "Remove a runner",
	"sparkwing runners install-service":             "Install a runner service under a dedicated OS user (root)",
	"sparkwing runners uninstall-service":           "Remove a dedicated-user runner service (root)",
	"sparkwing runs":                                "Inspect and control pipeline runs",
	"sparkwing runs annotations":                    "Read or append persistent job + step annotations",
	"sparkwing runs annotations add":                "Append an annotation to a job or step",
	"sparkwing runs annotations list":               "List annotations on a run",
	"sparkwing runs approvals":                      "List approval gates (pending and history)",
	"sparkwing runs approvals approve":              "Approve a pending approval-gate job",
	"sparkwing runs approvals deny":                 "Deny a pending approval-gate job",
	"sparkwing runs approvals list":                 "List pending approvals (or one run's history)",
	"sparkwing runs artifacts":                      "List or download a run’s committed artifact files",
	"sparkwing runs cancel":                         "Request cancellation of in-flight runs",
	"sparkwing runs pin":                            "Keep runs from retention until they are unpinned",
	"sparkwing runs unpin":                          "Return pinned runs to the retention rules",
	"sparkwing runs grep":                           "Search run log text",
	"sparkwing runs list":                           "List recent pipeline runs",
	"sparkwing runs logs":                           "Print a run's logs",
	"sparkwing runs prune":                          "Delete finished runs older than a threshold, or by id",
	"sparkwing runs retry":                          "Trigger fresh runs copying pipeline + args from old ones",
	"sparkwing runs stats":                          "Report run counts, success rate, and duration percentiles",
	"sparkwing runs timing":                         "Split recent runs' time into waiting, setup and running per job",
	"sparkwing runs status":                         "Read one run's status, attempts, notices and selected view",
	"sparkwing schedules":                           "Manage scheduled pipeline runs",
	"sparkwing schedules install":                   "Arm a repo's declared schedules on this host and install the OS timer",
	"sparkwing schedules list":                      "List the schedules armed on this host",
	"sparkwing schedules pause":                     "Pause a schedule",
	"sparkwing schedules resume":                    "Resume a paused schedule",
	"sparkwing schedules run":                       "Launch a schedule's pipeline now",
	"sparkwing schedules set":                       "Override a declared cadence on this host",
	"sparkwing schedules show":                      "Show one schedule's full record and its recent fires",
	"sparkwing schedules uninstall":                 "Disarm a repo's schedules, and remove the timer when nothing is left",
	"sparkwing secrets":                             "Manage secrets in this machine's local store or on a controller",
	"sparkwing secrets delete":                      "Remove a secret",
	"sparkwing secrets show":                        "Read a secret's value",
	"sparkwing secrets list":                        "List secret names + metadata",
	"sparkwing subscriptions":                       "Manage the team's run event subscriptions",
	"sparkwing subscriptions create":                "Subscribe a URL to run events",
	"sparkwing subscriptions delete":                "Delete a run event subscription",
	"sparkwing subscriptions list":                  "List run event subscriptions",
	"sparkwing subscriptions rotate-secret":         "Replace a subscription's signing secret",
	"sparkwing subscriptions show":                  "Show a run event subscription",
	"sparkwing secrets rotate":                      secretsRotateSynopsis,
	"sparkwing secrets set":                         secretsSetSynopsis,
	"sparkwing tokens":                              tokensSynopsis,
	"sparkwing tokens create":                       tokensCreateSynopsis,
	"sparkwing tokens list":                         tokensListSynopsis,
	"sparkwing tokens revoke":                       tokensRevokeSynopsis,
	"sparkwing tokens rotate":                       "Mint a replacement token with a grace window",
	"sparkwing update":                              "Update the CLI binary",
	"sparkwing pipeline upgrade":                    "Upgrade repository SDK pins",
	"sparkwing version":                             "Inspect versions (CLI, SDK, sparks)",
	"sparkwing version hold":                        "Show, set, or clear the operator ceiling on CLI upgrades",
	"sparkwing wingd":                               "Host the local controller (spawned by the CLI)",
	"sparkwing wingd run":                           "Serve the local controller in this process",
}

var (
	cmdSparkwing       = surfaceCommand("sparkwing")
	cmdDebug           = surfaceCommand("sparkwing debug")
	cmdPipelineTrigger = surfaceCommand("sparkwing pipeline trigger")
	cmdPipelineShow    = surfaceCommand("sparkwing pipeline show")
	cmdRun             = surfaceCommand("sparkwing run")
	cmdApprove         = surfaceCommand("sparkwing runs approvals approve")
	cmdDeny            = surfaceCommand("sparkwing runs approvals deny")
	cmdApprovals       = surfaceCommand("sparkwing runs approvals")
	cmdApprovalsList   = surfaceCommand("sparkwing runs approvals list")
	cmdAnnotations     = surfaceCommand("sparkwing runs annotations")
	cmdAnnotationsList = surfaceCommand("sparkwing runs annotations list")
	cmdAnnotationsAdd  = surfaceCommand("sparkwing runs annotations add")
)

var commandSectionOrder = []string{"Local", "Cloud", "Admin and help"}

var commandSectionSummaries = map[string]string{
	"Local":          "Run and inspect pipelines on this machine",
	"Cloud":          "Work with a controller you select with --profile",
	"Admin and help": "Operate a controller, maintain this install and find answers",
}

var commandSections = map[string]string{
	"sparkwing run":           "Local",
	"sparkwing runs":          "Local",
	"sparkwing pipeline":      "Local",
	"sparkwing secrets":       "Local",
	"sparkwing schedules":     "Local",
	"sparkwing cache":         "Local",
	"sparkwing dashboard":     "Local",
	"sparkwing daemon":        "Local",
	"sparkwing debug":         "Local",
	"sparkwing repos":         "Local",
	"sparkwing queue":         "Local",
	"sparkwing account":       "Cloud",
	"sparkwing login":         "Cloud",
	"sparkwing profiles":      "Cloud",
	"sparkwing runners":       "Cloud",
	"sparkwing pools":         "Cloud",
	"sparkwing team":          "Cloud",
	"sparkwing tokens":        "Cloud",
	"sparkwing subscriptions": "Cloud",
	"sparkwing billing":       "Cloud",
	"sparkwing overflow":      "Cloud",
	"sparkwing operator":      "Admin and help",
	"sparkwing update":        "Admin and help",
	"sparkwing version":       "Admin and help",
	"sparkwing doctor":        "Admin and help",
	"sparkwing completion":    "Admin and help",
	"sparkwing info":          "Admin and help",
	"sparkwing commands":      "Admin and help",
	"sparkwing docs":          "Admin and help",
	"sparkwing examples":      "Admin and help",
}

// hack: plain --help shows this intro in place of the reference rules, which --help-all adds back as details.
var commandIntros = map[string]string{
	"sparkwing account delete":         "Preview the teams and data removed with your account. Confirm your account ID and every listed team after a fresh sign-in to delete them.",
	"sparkwing runs":                   "Inspect past runs, read logs and artifacts, or cancel and retry work. Use a run ID from runs list.",
	"sparkwing runs annotations":       "Read or add annotations attached to a run.",
	"sparkwing runs annotations add":   "Add an info annotation to a job or step in a run.",
	"sparkwing runs annotations list":  "List the annotations recorded for a run.",
	"sparkwing runs approvals":         "List pending approvals and approve or deny a waiting job.",
	"sparkwing runs approvals approve": "Approve a waiting job so the run can continue.",
	"sparkwing runs approvals deny":    "Deny a waiting job and stop it from continuing.",
	"sparkwing runs approvals list":    "List pending approvals across runs, or the approvals and decisions for one run with --run.",
	"sparkwing runs artifacts":         "List or download the files a run published as artifacts.",
	"sparkwing runs cancel":            "Ask a running or queued run to stop. Jobs already running receive cancellation.",
	"sparkwing runs pin":               "Keep a run whatever its age or the retention limits, for example a release you may need to inspect later.",
	"sparkwing runs unpin":             "Let retention delete a run you pinned once it is past the retention limits.",
	"sparkwing runs grep":              "Search recorded log lines across runs. Filter by pipeline, run or time to narrow the results.",
	"sparkwing runs list":              "List recent runs with their IDs and outcomes. Use the ID to inspect status or read logs.",
	"sparkwing runs logs":              "Read recorded logs for a run, or follow new lines until it finishes.",
	"sparkwing runs prune":             "Remove old run history, locally or on a controller with --profile. Use --dry-run to preview what would be deleted.",
	"sparkwing runs retry":             "Start a new run using a previous run's inputs. Select failed jobs to avoid repeating successful work.",
	"sparkwing runs stats":             "Summarize run outcomes and execution times over a selected period.",
	"sparkwing runs timing":            "Compare recent pipeline timings and find the jobs that take the most time.",
	"sparkwing runs status":            "Show a run's outcome and jobs. Follow it to wait for a final result.",
	"sparkwing pipeline":               "Create, inspect and maintain this repository's pipelines, or trigger a run on a controller.",
	"sparkwing pipeline new":           "Add a Go or TypeScript pipeline from a template. Commit the generated source and dependency lockfiles.",
	"sparkwing pipeline list":          "List pipelines in this repository with their summaries and triggers.",
	"sparkwing pipeline upgrade":       "Update this repository's SDK pin to a published release. Preview the changes with --dry-run.",
	"sparkwing pipeline show":          "Show a pipeline's arguments and triggers without executing it. Use pipeline plan to see its jobs.",
	"sparkwing pipeline plan":          "Preview the jobs and steps a pipeline would select without executing them. Use --graph to export the initial declarations.",
	"sparkwing pipeline trigger":       "Submit a pipeline to a controller. The selected profile supplies its connection and credentials.",
	"sparkwing secrets":                "Manage secret values and plain variables used by pipelines. List names without revealing secret values.",
	"sparkwing daemon":                 "Inspect and manage the local controller that coordinates runs on this machine.",
	"sparkwing runners":                "Enroll and manage machines that execute jobs for a controller.",
	"sparkwing login":                  "Connect this machine to a controller by approving a short code in your browser. Save the connection as a profile.",
	"sparkwing profiles":               "Manage saved controller connections. Pass --profile to select one for a command.",
	"sparkwing cache":                  "Inspect and maintain the local pipeline build cache.",
	"sparkwing docs":                   "Search and read the documentation shipped with this CLI. Use docs search to find a topic.",
	"sparkwing examples":               "Browse complete example pipelines. Select a language or print one example's source.",
	"sparkwing run": "Run a pipeline from this repository on this machine. The local runner executes its jobs and the command prints their logs until the run finishes, then exits nonzero if the run failed.\n\n" +
		"Pass the pipeline's own arguments after --. `sparkwing run <pipeline> --help` lists the arguments a pipeline takes.\n\n" +
		"Look at past runs with `sparkwing runs list` and `sparkwing runs logs --run ID`. To run on a controller instead of this machine, use `sparkwing pipeline trigger <pipeline> --profile NAME`.\n\n" +
		"`sparkwing run --help-all` adds Cloud routing, publication, CI use without the shared controller, step windows and every flag.",
	"sparkwing __complete":                          "Print shell completion candidates for the supplied command words.",
	"sparkwing __sdk-install":                       "Install the SDK entry described by a request on stdin and print the command that runs it.",
	"sparkwing __runner-account-write":              "Write runner enrollment and copy the runner binary into the dedicated account.",
	"sparkwing __runner-account-read":               "Read the dedicated account's runner name, controller and token prefix.",
	"sparkwing __runner-account-pause":              "Pause the dedicated account's runner, or resume it with --resume.",
	"sparkwing __tick":                              "Evaluate armed local schedules, starting the local controller when needed.",
	"sparkwing wingd activate":                      "Authorize staged controller and restore executables for a stopped local home.",
	"sparkwing wingd runner":                        "Run the local runner instance selected by its supervising controller.",
	"sparkwing wingd run":                           "Run the local controller in the foreground for the selected state home.",
	"sparkwing billing balance":                     "Show the team's prepaid Cloud balance in credits and dollars.",
	"sparkwing billing refill":                      "Show automatic credit refill settings, or change them with the refill flags. Changes require team ownership.",
	"sparkwing billing request-tier":                "Ask the operators for higher Cloud standing or payment limits. Only team owners can send a request.",
	"sparkwing billing standing":                    "Show the team's Cloud standing and the outcome of its latest standing request.",
	"sparkwing cache explain":                       "Show the inputs that determine whether this repository's pipeline binary can be reused.",
	"sparkwing cache status":                        "Show the local pipeline cache's size, limits and recent entries. Use --docs to inspect the downloaded docs cache.",
	"sparkwing cache prune":                         "Remove old, unused pipeline binaries to meet cache limits. Use --docs to clear downloaded documentation instead.",
	"sparkwing cache warm":                          "Prepare this repository's pipelines for a later run by compiling Go source or installing TypeScript dependencies.",
	"sparkwing completion":                          "Print a completion script for the shell named by --shell.",
	"sparkwing daemon events":                       "Read retained local controller events. Filter by run, event kind or age to narrow the output.",
	"sparkwing daemon install":                      "Install the local controller as a login service on Linux or macOS.",
	"sparkwing daemon profile":                      "Capture a CPU, memory, goroutine or contention profile of the running local controller and save it to a private file.",
	"sparkwing daemon restart":                      "Restart the local controller while its runner and held jobs keep running.",
	"sparkwing daemon start":                        "Start the local controller for this home, or confirm that one is already running.",
	"sparkwing daemon status":                       "Show whether the local controller is running, stopping or stopped.",
	"sparkwing daemon stop":                         "Stop the local controller, dashboard and runner after held work drains. A stop that exceeds its wait continues draining in the background.",
	"sparkwing daemon uninstall":                    "Remove the local controller's login service registration.",
	"sparkwing dashboard logs":                      "Read the local dashboard log tail, or follow new lines with --follow.",
	"sparkwing dashboard open":                      "Print a one-time sign-in link for the local dashboard, starting the local controller if needed.",
	"sparkwing dashboard status":                    "Show the local controller's status and dashboard address.",
	"sparkwing debug attach":                        "Attach a shell to a running job's Kubernetes target. Cloud jobs do not support shell attachment.",
	"sparkwing debug show":                          "Show a job's public execution details and current pause state.",
	"sparkwing debug resume":                        "Resume a paused job in the selected run.",
	"sparkwing docs list":                           "List documentation topics. Use --guides for reading guides or --versions for published docs versions.",
	"sparkwing docs migrations":                     "Read migration guides for a release or a range of releases.",
	"sparkwing docs read":                           "Read a documentation topic or guide. Use --section to start at a specific line.",
	"sparkwing docs search":                         "Search the embedded documentation for sections that match your question.",
	"sparkwing doctor":                              "Inspect local controller, service version and store compatibility diagnostics.",
	"sparkwing info":                                "Show Sparkwing's capabilities and the selected repository's pipeline setup. Use --for-agent for agent orientation.",
	"sparkwing operator limits set":                 "Change an operational limit or signup setting under operator authority. Values above deployment ceilings are refused.",
	"sparkwing operator limits show":                "Show operational limits and visible runner usage under operator authority.",
	"sparkwing operator object-store reset-breaker": "Clear the controller's tripped object-store budget breaker under operator authority.",
	"sparkwing operator object-store status":        "Show the controller's object-store request budget and breaker state.",
	"sparkwing operator object-store show-settings": "Show retention windows, the database alarm threshold and the default storage tier.",
	"sparkwing operator object-store set-retention": "Update either retention window or both. Zero disables expiration for that window. Each worker uses the new value on its next pass without a restart.",
	"sparkwing operator secrets rotate":             "Reseal the controller's stored secrets and keys under its current encryption key. Use --verify to check remaining old-key rows without writing.",
	"sparkwing operator teams create":               "Create a team and print its first administrator credential once. Existing or retired slugs are refused.",
	"sparkwing operator teams reissue-admin":        "Print a fresh administrator credential once for a team nobody signs in to. Teams with members who sign in or open invitations are refused.",
	"sparkwing operator teams show":                 "Show a team and the protected node label used for its Cloud capacity.",
	"sparkwing operator tokens create":              "Issue a deployment service credential and print its bearer once.",
	"sparkwing operator tokens list":                "List deployment service credential metadata without revealing bearers.",
	"sparkwing operator tokens revoke":              "Revoke the deployment service credential selected by its prefix.",
	"sparkwing operator tokens rotate":              "Replace a deployment service credential and print its new bearer once.",
	"sparkwing operator warm-capacity set":          "Set the warm Cloud capacity policy for one hardware class.",
	"sparkwing operator warm-capacity show":         "Show warm Cloud capacity policies and job start-time metrics.",
	"sparkwing overflow set":                        "Set your monthly Cloud overflow allowance, or remove your saved cap with --uncapped.",
	"sparkwing overflow show":                       "Show your monthly Cloud overflow allowance and usage.",
	"sparkwing pipeline hooks install":              "Install this repository's Git hooks from the triggers declared in sparkwing.yaml.",
	"sparkwing pipeline hooks status":               "Show which declared Sparkwing Git hooks are installed or missing.",
	"sparkwing pipeline hooks uninstall":            "Remove this repository's Sparkwing-managed Git hooks.",
	"sparkwing pipeline lint":                       "Check Go pipeline source for common mistakes. Use --rules to read the rules. TypeScript lint is unsupported.",
	"sparkwing pipeline sparks add":                 "Add a Go library to this project's sparks declarations.",
	"sparkwing pipeline sparks catalog":             "List the reusable blocks a sparks library offers.",
	"sparkwing pipeline sparks delete":              "Remove a library from this project's sparks declarations.",
	"sparkwing pipeline sparks inflate":             "Copy a sparks library's source into this repository and replace its dependency with the local copy.",
	"sparkwing pipeline sparks lint":                "Validate a sparks library's spark.json manifest.",
	"sparkwing pipeline sparks list":                "List this project's declared sparks libraries and resolved versions.",
	"sparkwing pipeline sparks update":              "Resolve every declared sparks library again and update the project's dependency overlay.",
	"sparkwing pools allow":                         "Add an access rule for a reserved runner pool. Repositories must have independently verified authority.",
	"sparkwing pools disallow":                      "Remove an access rule from a reserved runner pool.",
	"sparkwing pools list":                          "List the team's reserved runner pools, their runners and access rules.",
	"sparkwing profiles add":                        "Save a controller connection and credential as a named profile.",
	"sparkwing profiles delete":                     "Remove a saved controller connection and revoke its token. Use --keep-token to remove only the local profile.",
	"sparkwing profiles list":                       "List saved controller connections without revealing their credentials.",
	"sparkwing profiles set":                        "Change a saved profile's controller URL or replace its token from stdin.",
	"sparkwing profiles show":                       "Show one saved controller connection without revealing its credential.",
	"sparkwing queue list":                          "Show admission capacity, running holders and waiting work. Use --group to inspect one concurrency group.",
	"sparkwing queue priority":                      "Change a local run's admission priority. Use --set front or --set back to move it within the waiting queue.",
	"sparkwing repos add":                           "Register a local checkout in Sparkwing's repository inventory. Pass its path with --checkout.",
	"sparkwing repos delete":                        "Remove a local checkout from Sparkwing's repository inventory. Pass its path with --checkout.",
	"sparkwing repos show":                          "Show the registered repository and checkout selected by --checkout.",
	"sparkwing repos list":                          "List registered repositories and their SDK versions. Use --checkouts to inspect individual checkouts.",
	"sparkwing repos prune":                         "Remove repository inventory entries for checkouts that no longer contain a .sparkwing directory.",
	"sparkwing repos update":                        "Update registered repositories to a published SDK release. Use --dry-run to preview the changes.",
	"sparkwing runners add":                         "Enroll a machine to run jobs for a controller. Personal runners can use browser approval. Shared runners require an administrator session on stdin.",
	"sparkwing runners delete":                      "Revoke a runner's credential and remove its enrollment.",
	"sparkwing runners install-service":             "Install a runner service under the dedicated OS account named by --service-user. Requires root.",
	"sparkwing runners uninstall-service":           "Remove the runner service for the dedicated OS account named by --service-user. Requires root.",
	"sparkwing runners list":                        "List runners registered with the selected controller.",
	"sparkwing runners pause":                       "Pause an enrolled runner so it stops taking new work.",
	"sparkwing runners resume":                      "Resume an enrolled runner so it can take new work again.",
	"sparkwing schedules install":                   "Install this repository's declared schedules locally or on the selected controller.",
	"sparkwing schedules list":                      "List installed schedules and their status. Use --next to show upcoming fire times.",
	"sparkwing schedules pause":                     "Pause a schedule's future automatic runs.",
	"sparkwing schedules resume":                    "Resume a paused schedule's automatic runs.",
	"sparkwing schedules run":                       "Start a schedule immediately using its saved configuration.",
	"sparkwing schedules set":                       "Override an installed schedule's timing, arguments or source pin. Use --reset to restore its declared settings.",
	"sparkwing schedules show":                      "Show a schedule's settings and recent fires. Use --next to preview upcoming fires.",
	"sparkwing schedules uninstall":                 "Remove installed schedules locally or from the selected controller.",
	"sparkwing secrets delete":                      "Delete the selected secret or variable without revealing its value.",
	"sparkwing secrets show":                        "Read a plain variable's value. Masked secrets are available only to pipeline runs that declare them.",
	"sparkwing secrets list":                        "List secret and variable names and metadata without revealing values.",
	"sparkwing secrets rotate":                      "Re-encrypt stored secrets under the current key and report rows that could not be rotated.",
	"sparkwing secrets set":                         "Store or replace a secret from stdin, a file or --value. Use --variable to store a plain value.",
	"sparkwing subscriptions create":                "Create a webhook subscription for team run events and print its signing secret once.",
	"sparkwing subscriptions delete":                "Delete a webhook subscription and its pending deliveries.",
	"sparkwing subscriptions list":                  "List the team's webhook subscriptions without their signing secrets. Requires team administration.",
	"sparkwing subscriptions rotate-secret":         "Replace a webhook subscription's signing secret and print the new secret once.",
	"sparkwing subscriptions show":                  "Show one webhook subscription's settings without its signing secret.",
	"sparkwing team delete":                         "Delete the team named by --confirm under its owner's authority. Active work is cancelled and team data is removed.",
	"sparkwing team settings set":                   "Change team policies for machine enrollment, job routing, child runs or trusted cache writes.",
	"sparkwing team settings show":                  "Show team policies for machine enrollment, job routing, child runs and trusted cache writes.",
	"sparkwing tokens create":                       "Create a team API credential with the requested scopes and print its bearer once.",
	"sparkwing tokens list":                         "List team credential metadata without revealing bearers.",
	"sparkwing tokens revoke":                       "Revoke the team credential selected by its prefix.",
	"sparkwing tokens rotate":                       "Replace a team credential and print its new bearer once.",
	"sparkwing update":                              "Update installed Sparkwing software from verified release assets. Use --dry-run to preview the update.",
	"sparkwing version":                             "Show installed component versions and update availability. Use --offline to skip release lookups.",
	"sparkwing version hold":                        "Show or change the version ceiling that `sparkwing update` will not pass.",
}

var briefFlags = map[string]bool{
	"sparkwing run --detach":   true,
	"sparkwing run --dry-run":  true,
	"sparkwing run --only":     true,
	"sparkwing run --ref":      true,
	"sparkwing run --verbose":  true,
	"sparkwing run --output":   true,
	"sparkwing run --help":     true,
	"sparkwing run --help-all": true,
}

var commandExamples = map[string][]Example{
	"sparkwing operator object-store set-retention": {{"Keep finished runs for 30 days", "sparkwing operator object-store set-retention --run-retention-days 30"}},

	"sparkwing billing balance":  {{"Show the balance", "sparkwing billing balance --profile prod"}, {"Print only the credits", "sparkwing billing balance --profile prod -o plain"}},
	"sparkwing runs":             {{"Find a run to inspect", "sparkwing runs list"}},
	"sparkwing pipeline":         {{"Inspect the available pipelines", "sparkwing pipeline list"}},
	"sparkwing pipeline upgrade": {{"Preview the SDK update", "sparkwing pipeline upgrade --dry-run"}},
	"sparkwing pipeline plan":    {{"Preview the build pipeline", "sparkwing pipeline plan --pipeline build"}, {"Export the declared build graph", "sparkwing pipeline plan --pipeline build --graph -o json"}},
	"sparkwing secrets":          {{"List names without secret values", "sparkwing secrets list"}},
	"sparkwing daemon":           {{"Inspect the local controller", "sparkwing daemon status"}},
	"sparkwing runners":          {{"List registered runners", "sparkwing runners list --profile prod"}},
	"sparkwing profiles":         {{"List saved connections", "sparkwing profiles list"}},
	"sparkwing cache":            {{"Explain the next pipeline build", "sparkwing cache explain"}},
	"sparkwing docs":             {{"Find documentation about secrets", "sparkwing docs search --search secrets"}},
	"sparkwing examples":         {{"List TypeScript examples", "sparkwing examples --language typescript"}},
	"sparkwing runs timing":      {{"Compare recent build timings", "sparkwing runs timing --pipeline build"}},
	"sparkwing runs artifacts":   {{"List a run's artifacts", "sparkwing runs artifacts --run RUN_ID"}},
	"sparkwing daemon status":    {{"Inspect local controller readiness", "sparkwing daemon status"}},
	"sparkwing profiles list":    {{"List saved controller connections", "sparkwing profiles list"}},
	"sparkwing run": {
		{"Run the hello pipeline on this machine", "sparkwing run hello"},
		{"Pass arguments to the pipeline after --", "sparkwing run deploy -- --env staging"},
		{"List the arguments a pipeline takes", "sparkwing run deploy --help"},
	},
	"sparkwing runs list": {
		{"Show recent runs", "sparkwing runs list"},
		{"Show failed runs of one pipeline", "sparkwing runs list --pipeline build --status failed"},
	},
	"sparkwing runs status": {
		{"Show a run's jobs and outcome", "sparkwing runs status --run RUN_ID"},
		{"Wait until a run finishes", "sparkwing runs status --run RUN_ID --follow"},
	},
	"sparkwing runs logs": {
		{"Read a run's logs", "sparkwing runs logs --run RUN_ID"},
		{"Follow one job's log while it runs", "sparkwing runs logs --run RUN_ID --job build --follow"},
	},
	"sparkwing runs grep": {
		{"Search the last day's logs", "sparkwing runs grep --grep timeout --since 24h"},
		{"Search one run's logs", "sparkwing runs grep --run RUN_ID --grep timeout"},
	},
	"sparkwing runs cancel": {
		{"Cancel a run", "sparkwing runs cancel --run RUN_ID"},
	},
	"sparkwing runs pin": {
		{"Keep a run from retention", "sparkwing runs pin --run RUN_ID"},
	},
	"sparkwing runs unpin": {
		{"Let retention delete a run again", "sparkwing runs unpin --run RUN_ID"},
	},
	"sparkwing runs retry": {
		{"Retry only the failed jobs of a run", "sparkwing runs retry --run RUN_ID --failed"},
	},
	"sparkwing pipeline list": {
		{"List this repository's pipelines", "sparkwing pipeline list"},
		{"Find pipelines about deploys", "sparkwing pipeline list --search deploy"},
	},
	"sparkwing pipeline show": {
		{"Show a pipeline's arguments and triggers", "sparkwing pipeline show --pipeline build"},
	},
	"sparkwing pipeline new": {
		{"Add a pipeline to this repository", "sparkwing pipeline new --pipeline lint"},
	},
	"sparkwing pipeline trigger": {
		{"Run a pipeline on a controller", "sparkwing pipeline trigger deploy --profile prod"},
		{"Return as soon as the controller accepts it", "sparkwing pipeline trigger deploy --profile prod --detach"},
	},
	"sparkwing secrets set": {
		{"Store a secret from a file", "sparkwing secrets set --secret DEPLOY_TOKEN --file token.txt"},
		{"Store a plain variable", "sparkwing secrets set --secret REGION --value us-east-1 --variable"},
	},
	"sparkwing secrets show": {
		{"Read a variable", "sparkwing secrets show --secret REGION"},
	},
	"sparkwing secrets list": {
		{"List secret names without values", "sparkwing secrets list"},
	},
	"sparkwing secrets delete": {
		{"Delete a secret", "sparkwing secrets delete --secret DEPLOY_TOKEN"},
	},
	"sparkwing schedules list": {
		{"List this repository's schedules", "sparkwing schedules list"},
	},
	"sparkwing schedules show": {
		{"Show a schedule and its next three fires", "sparkwing schedules show --schedule nightly --next 3"},
	},
	"sparkwing profiles add": {
		{"Save a controller connection, reading the token from stdin", "sparkwing profiles add --controller https://ci.example.com --profile prod --token-stdin"},
	},
	"sparkwing login": {
		{"Sign this machine in to a controller through the browser", "sparkwing login --controller https://ci.example.com"},
	},
	"sparkwing dashboard open": {
		{"Print a sign-in link for the local dashboard", "sparkwing dashboard open"},
	},
	"sparkwing daemon start": {
		{"Start the local controller for this home", "sparkwing daemon start"},
	},
	"sparkwing daemon stop": {
		{"Stop the local controller, dashboard and runner", "sparkwing daemon stop"},
	},
	"sparkwing docs search": {
		{"Search the documentation", "sparkwing docs search --search secrets"},
	},
	"sparkwing cache explain": {
		{"Show why the next run reuses or rebuilds the pipeline binary", "sparkwing cache explain"},
	},
	"sparkwing cache status":   {{"Inspect the pipeline binary cache", "sparkwing cache status"}},
	"sparkwing cache prune":    {{"Prune unused binaries to the configured limits", "sparkwing cache prune"}},
	"sparkwing cache warm":     {{"Prepare this repository's pipelines", "sparkwing cache warm"}},
	"sparkwing completion":     {{"Print Bash completions", "sparkwing completion --shell bash"}},
	"sparkwing daemon events":  {{"Read events for one run", "sparkwing daemon events --run RUN_ID"}},
	"sparkwing daemon restart": {{"Restart the local controller", "sparkwing daemon restart"}},
	"sparkwing daemon profile": {
		{"Sample the controller's CPU for 20 seconds", "sparkwing daemon profile --type cpu --seconds 20 --dest controller.cpu.pprof"},
		{"Save a heap snapshot", "sparkwing daemon profile --type heap --dest controller.heap.pprof"},
	},
	"sparkwing dashboard status":       {{"Show the local dashboard address", "sparkwing dashboard status"}},
	"sparkwing dashboard logs":         {{"Read the last 40 dashboard log lines", "sparkwing dashboard logs --tail 40"}},
	"sparkwing debug show":             {{"Inspect one job's public diagnostics", "sparkwing debug show --run RUN_ID --job build"}},
	"sparkwing debug resume":           {{"Resume a paused job", "sparkwing debug resume --run RUN_ID --job build"}},
	"sparkwing docs list":              {{"List reading guides", "sparkwing docs list --guides"}},
	"sparkwing docs read":              {{"Read the authoring guide", "sparkwing docs read --guide authoring"}},
	"sparkwing docs migrations":        {{"Read a release migration guide", "sparkwing docs migrations --version v0.74.0"}},
	"sparkwing info":                   {{"Show agent orientation for this repository", "sparkwing info --for-agent"}},
	"sparkwing pipeline hooks status":  {{"Check this repository's Git hooks", "sparkwing pipeline hooks status"}},
	"sparkwing pipeline hooks install": {{"Install this repository's declared Git hooks", "sparkwing pipeline hooks install"}},
	"sparkwing pipeline lint":          {{"Check this repository's Go pipelines", "sparkwing pipeline lint"}},
	"sparkwing profiles show":          {{"Inspect a saved connection", "sparkwing profiles show --profile prod"}},
	"sparkwing profiles delete":        {{"Remove a local profile while keeping its token", "sparkwing profiles delete --profile prod --keep-token"}},
	"sparkwing queue list":             {{"Inspect waiting work and admission capacity", "sparkwing queue list"}},
	"sparkwing repos list":             {{"List registered checkouts", "sparkwing repos list --checkouts"}},
	"sparkwing schedules pause":        {{"Pause an installed schedule", "sparkwing schedules pause --schedule nightly"}},
	"sparkwing schedules resume":       {{"Resume a paused schedule", "sparkwing schedules resume --schedule nightly"}},
	"sparkwing update":                 {{"Preview an installed software update", "sparkwing update --dry-run"}},
	"sparkwing version":                {{"Show installed versions without checking releases", "sparkwing version --offline"}},
}
