package projectconfig

import "github.com/sparkwing-dev/sparkwing/pkg/pipelines"

// Config excludes connection credentials because a checkout cannot choose where
// a user's secrets are sent. Nil optional fields mean unset; explicit null fails.
type Config struct {
	// AllowSecretFiles names repository-relative upload exceptions. Secret-value scanning still applies.
	AllowSecretFiles []string `yaml:"allow_secret_files,omitempty" json:"allow_secret_files,omitempty"`
	// Defaults applies to every pipeline in the repository.
	Defaults *Defaults `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	// Pipelines lists the pipelines this repository can run.
	Pipelines []Pipeline `yaml:"pipelines,omitempty" json:"pipelines,omitempty"`
	// Sparks pins shared pipeline libraries.
	Sparks []Spark `yaml:"sparks,omitempty" json:"sparks,omitempty"`
}

// Defaults applies even when a pipeline has no entry in the project file.
type Defaults struct {
	// Cancellation applies to pipelines that omit their own policy.
	Cancellation *pipelines.Cancellation `yaml:"cancellation,omitempty" json:"cancellation,omitempty"`
	// Run limits where every pipeline may run.
	Run *RunRestrictions `yaml:"run,omitempty" json:"run,omitempty"`
	// Args supplies argument defaults keyed by CLI flag name. A pipeline's own args override them key by key.
	Args map[string]string `yaml:"args,omitempty" json:"args,omitempty"`
	// Guards applies to pipelines that omit their own guards.
	Guards *Guards `yaml:"guards,omitempty" json:"guards,omitempty"`
	// Requires applies to pipelines that omit their own requires.
	Requires []string `yaml:"requires,omitempty" json:"requires,omitempty"`
	// Prefers applies to pipelines that omit their own prefers.
	Prefers []string `yaml:"prefers,omitempty" json:"prefers,omitempty"`
}

// Pipeline keeps author declarations separate from the host's sealed run spec.
type Pipeline struct {
	// Cancellation bounds active standalone runs of this pipeline on each branch. It replaces this
	// project's default.
	Cancellation *pipelines.Cancellation `yaml:"cancellation,omitempty" json:"cancellation,omitempty"`
	// Run limits where this pipeline may run.
	Run *RunRestrictions `yaml:"run,omitempty" json:"run,omitempty"`
	// Name is the invocable name (`sparkwing run <name>`), independent of the SDK registration key. It
	// must match `^[A-Za-z0-9][A-Za-z0-9._-]*$`.
	Name string `yaml:"name" json:"name"`
	// Entrypoint is the key the SDK registered this entry's pipeline under, such as
	// sparkwing.Register("Deploy", ...).
	Entrypoint string `yaml:"entrypoint" json:"entrypoint"`
	// Description is the one-line summary surfaced by `pipeline list`.
	Description *string `yaml:"description,omitempty" json:"description,omitempty"`
	// Hidden omits the entry from default `pipeline list` output. `list --all` shows the entry, and
	// `sparkwing run` accepts its exact name.
	Hidden *bool `yaml:"hidden,omitempty" json:"hidden,omitempty"`
	// Source selects the Git ref to compile. Jobs still execute in the submitted checkout.
	Source *string `yaml:"source,omitempty" json:"source,omitempty"`
	// Profile pins the pipeline to one controller profile. `sparkwing run` refuses the pipeline, and
	// `sparkwing pipeline trigger` requires --profile with this name.
	Profile *string `yaml:"profile,omitempty" json:"profile,omitempty"`
	// Args supplies argument defaults keyed by CLI flag name. They rank above a field's `default` tag
	// and below a flag on the command line.
	Args map[string]string `yaml:"args,omitempty" json:"args,omitempty"`
	// Guards refuses a run before any step starts, depending on where it was dispatched, its arguments
	// and its git branch. It replaces the whole default block, even when empty.
	Guards *Guards `yaml:"guards,omitempty" json:"guards,omitempty"`
	// Requires lists runner labels every job in the pipeline needs, added to the job's own.
	Requires []string `yaml:"requires,omitempty" json:"requires,omitempty"`
	// Prefers lists runner labels that rank eligible runners for every job in the pipeline. It
	// replaces a job's own preference.
	Prefers []string `yaml:"prefers,omitempty" json:"prefers,omitempty"`
	// SourceFiles names untracked files to add when a run uploads this checkout to Cloud. The machine's
	// run.routing.source_files must also approve each one.
	SourceFiles []string `yaml:"source_files,omitempty" json:"source_files,omitempty"`
	// On declares the triggers that start this pipeline. Without it, the pipeline runs only by name.
	On *Events `yaml:"on,omitempty" json:"on,omitempty"`
	// Placement orders where repository-proven runs of this pipeline place
	// their jobs. Only the verified default-branch copy takes effect.
	Placement *Placement `yaml:"placement,omitempty" json:"placement,omitempty"`
	// Jobs holds per-job overrides keyed by job ID.
	Jobs map[string]JobOverride `yaml:"jobs,omitempty" json:"jobs,omitempty"`
}

// Placement is an ordered tier list. The list is the whole allowed set:
// a target that is not listed never runs the job.
type Placement struct {
	// Prefer lists the tiers in order. A target that is not listed never runs the job, and an empty list
	// keeps the routing the job has without placement.
	Prefer []PlacementTier `yaml:"prefer" json:"prefer"`
}

// PlacementTier is one tier of a placement list.
type PlacementTier struct {
	// Target is team, name=<runner>, cloud or github-actions.
	Target string `yaml:"target" json:"target"`
	// Labels narrows a team or name= tier to runners with these labels.
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
	// Hold is how long later tiers wait for this one, as a Go duration. Default 0s.
	Hold *string `yaml:"hold,omitempty" json:"hold,omitempty"`
	// Workflow is a github-actions tier's approved workflow file under .github/workflows/.
	Workflow *string `yaml:"workflow,omitempty" json:"workflow,omitempty"`
	// Runner is a github-actions tier's hosted runner image.
	Runner *string `yaml:"runner,omitempty" json:"runner,omitempty"`
}

// JobOverride carries only placement; requirements stay in the SDK and the
// pipeline's requires. A present placement replaces the pipeline list, and an
// empty prefer list restores the job's routing without repository placement.
type JobOverride struct {
	// Placement replaces the pipeline's placement for this job.
	Placement *Placement `yaml:"placement,omitempty" json:"placement,omitempty"`
}

// RunRestrictions limits machine-authorized burst routing.
type RunRestrictions struct {
	// Route accepts only local, which makes `sparkwing run` refuse --route cloud and --route burst.
	Route *string `yaml:"route,omitempty" json:"route,omitempty"`
	// LocalSecrets lists secret names for readers and has no effect. The machine's
	// run.routing.local_secrets decides which secrets resolve on the submitting machine.
	LocalSecrets []string `yaml:"local_secrets,omitempty" json:"local_secrets,omitempty"`
}

// Guards replaces the complete lower-priority block, including when empty.
type Guards struct {
	// When refuses the run unless every token matches. Tokens are `where:local`, `where:controller`,
	// `arg:<flag>=<value>`, `git:branch=<name>` and `git:branch=default`. An `arg:` token reads
	// the arguments the run executes with, defaults included.
	When []string `yaml:"when,omitempty" json:"when,omitempty"`
	// Unless refuses the run when any token matches. It takes the same tokens as when.
	Unless []string `yaml:"unless,omitempty" json:"unless,omitempty"`
}

// Events contains only events with an intake implementation.
type Events struct {
	// Push fires on a git push the controller receives via webhook.
	Push *PushEvent `yaml:"push,omitempty" json:"push,omitempty"`
	// PullRequest fires on a GitHub pull_request event the controller receives via webhook. The run
	// checks out the PR head; base ref and PR number reach the pipeline on RunContext.Trigger.PullRequest.
	PullRequest *PullRequestEvent `yaml:"pull_request,omitempty" json:"pull_request,omitempty"`
	// Schedule lists the cron cadences that fire the pipeline.
	Schedule []Schedule `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	// PreCommit fires from the installed git pre-commit hook. Write it as an empty mapping, {}.
	PreCommit *Hook `yaml:"pre_commit,omitempty" json:"pre_commit,omitempty"`
	// PrePush fires from the installed git pre-push hook. Write it as an empty mapping, {}.
	PrePush *Hook `yaml:"pre_push,omitempty" json:"pre_push,omitempty"`
	// PostCommit fires from the installed git post-commit hook, after the commit is recorded, and never
	// blocks the commit. Write it as an empty mapping, {}.
	PostCommit *Hook `yaml:"post_commit,omitempty" json:"post_commit,omitempty"`
}

// PushEvent filters an authenticated push; it cannot establish repository trust.
type PushEvent struct {
	// Branches filters repository automation with Go path.Match globs.
	Branches []string `yaml:"branches,omitempty" json:"branches,omitempty"`
	// Paths requires complete changed-file evidence; repository automation
	// refuses declarations with this filter.
	Paths []string `yaml:"paths,omitempty" json:"paths,omitempty"`
}

// PullRequestEvent filters intake without changing the fork-PR refusal.
type PullRequestEvent struct {
	// Actions defaults to opened, synchronize, and reopened. Repository
	// automation also supports closed and ready_for_review.
	Actions []string `yaml:"actions,omitempty" json:"actions,omitempty"`
	// Branches filters the pull request's base branch with Go path.Match globs.
	Branches []string `yaml:"branches,omitempty" json:"branches,omitempty"`
}

// Schedule identifies a durable schedule separately from any run it starts.
type Schedule struct {
	// Name distinguishes several cadences on one pipeline and appears in `sparkwing schedules list`
	// as <repo>/<pipeline>/<name>. Required once a pipeline declares more than one entry. A lone
	// entry is named "default". The name matches `^[a-z0-9][a-z0-9-]*$` and is at most 40 characters.
	Name *string `yaml:"name,omitempty" json:"name,omitempty"`
	// Cron is a five-field cron expression (minute hour day-of-month month day-of-week) with the usual
	// lists, ranges, steps, month and day names, and the @hourly/@daily/@weekly/@monthly/@yearly aliases.
	Cron string `yaml:"cron" json:"cron"`
	// Where says which side fires this entry: "local" fires from a host that armed it with
	// `sparkwing schedules install`, "controller" from a controller it was installed on. Declare one
	// entry per side to fire from both.
	Where string `yaml:"where" json:"where"`
	// TZ is the IANA zone the expression is read in, such as America/Denver. Default UTC. The word
	// "local" means the zone of the host that runs the schedule.
	TZ *string `yaml:"tz,omitempty" json:"tz,omitempty"`
	// Overlap decides what happens when the cadence comes due while the previous scheduled run is still
	// running: "skip" (default) records the fire as skipped, "queue" launches it and lets admission order it.
	Overlap *string `yaml:"overlap,omitempty" json:"overlap,omitempty"`
	// CatchUp is how long after its due minute a fire may still happen when the host was asleep or the
	// timer was late, as a Go duration from 2m to 24h. Default 1h. The parser refuses a value outside that
	// range. A due minute older than the window is recorded as missed.
	CatchUp *string `yaml:"catch_up,omitempty" json:"catch_up,omitempty"`
	// Args supplies argument values for this cadence's runs, keyed by CLI flag name. They rank above the
	// pipeline's args and below a host's own override for the schedule.
	Args map[string]string `yaml:"args,omitempty" json:"args,omitempty"`
}

// Hook requires an empty mapping so misspelled hook settings cannot be ignored.
type Hook struct{}

// Spark pins a library independently of the controller connection.
type Spark struct {
	// Name is an advisory display label.
	Name string `yaml:"name" json:"name"`
	// Source is the library's Go module path.
	Source string `yaml:"source" json:"source"`
	// Version is an exact tag, a semver range or latest.
	Version string `yaml:"version" json:"version"`
}
