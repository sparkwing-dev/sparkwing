// safety: Package runspec carries immutable run inputs across both seal points.
// Credential authorization, setting resolution and plan validation belong to their owners.
package runspec

import (
	"encoding/json"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// safety: Optional preserves an explicitly selected zero separately from absence.
type Optional[T any] struct {
	Set   bool `json:"set"`
	Value T    `json:"value"`
}

// safety: Hash is a lowercase SHA-256 of canonical, versioned JSON.
type Hash string

// safety: RepoKey identifies a repository without conferring authority.
type RepoKey string

// safety: AttemptIdentity uses a node-wide positive Attempt that never resets.
// Generation is a fence attribute, not the attempt ordinal or its identity.
type AttemptIdentity struct {
	Team       string `json:"team"`
	RunID      string `json:"run_id"`
	NodeID     string `json:"job_id"`
	Attempt    int64  `json:"attempt"`
	Generation int64  `json:"generation"`
}

// safety: RepoInput supplies independently resolved identity facts, never authorization.
type RepoInput struct {
	GitHubRepositoryID Optional[int64]
	RemoteURL          string
	AbsolutePath       string
	Display            string
}

// RunConcurrency carries a resolved policy for one repository, pipeline and ref.
type RunConcurrency struct {
	Repository    RepoKey `json:"repository"`
	Ref           string  `json:"ref"`
	MaxActiveRuns int     `json:"max_active_runs"`
	Eviction      string  `json:"eviction"`
}

// safety: Repository retains a human spelling beside the canonical key.
type Repository struct {
	Key     RepoKey `json:"key"`
	Display string  `json:"display"`
}

// caseInsensitiveProviders is the complete approved path-folding set.
var caseInsensitiveProviders = []string{"gitlab.com", "bitbucket.org"}

// safety: RepoUse separates machine-local storage from controller authorization scopes.
type RepoUse string

const (
	RepoMachineStore   RepoUse = "machine_store"
	RepoAccessRule     RepoUse = "access_rule"
	RepoControllerMemo RepoUse = "controller_memo"
)

// safety: IntakeMode prevents published history from obtaining executable owner claims.
type IntakeMode string

const (
	IntakeExecute IntakeMode = "execute"
	IntakePublish IntakeMode = "publish"
)

// safety: Dispatch selects the owner of scheduling after acceptance.
type Dispatch string

const (
	DispatchHost       Dispatch = "host"
	DispatchController Dispatch = "controller"
)

// safety: Origin identifies the intake path without making it a trust assertion.
type Origin string

const (
	OriginLocal    Origin = "local"
	OriginTrigger  Origin = "trigger"
	OriginApp      Origin = "github_app"
	OriginSchedule Origin = "schedule"
	OriginChild    Origin = "child"
	OriginRetry    Origin = "retry"
	OriginActions  Origin = "github_actions"
	OriginPublish  Origin = "publish"
)

// Hook names the managed Git hook that submitted a local run. It chooses the
// admission class a run gets when nothing else sets one; it is not a setting.
type Hook string

const (
	HookPreCommit  Hook = "pre-commit"
	HookPrePush    Hook = "pre-push"
	HookPostCommit Hook = "post-commit"
)

// Known reports whether h is a hook whose runs Sparkwing classifies.
func (h Hook) Known() bool {
	return h == HookPreCommit || h == HookPrePush || h == HookPostCommit
}

// safety: Actor preserves the original actor when a different person retries a run.
type Actor struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Display string `json:"display"`
}

// safety: PullRequest keeps base and head facts so intake can refuse forks before award.
type PullRequest struct {
	Label    string         `json:"label,omitempty"`
	Merged   Optional[bool] `json:"merged"`
	Number   int64          `json:"number"`
	Action   string         `json:"action"`
	BaseRepo RepoKey        `json:"base_repo"`
	HeadRepo RepoKey        `json:"head_repo"`
	BaseRef  string         `json:"base_ref"`
	HeadRef  string         `json:"head_ref"`
	BaseSHA  string         `json:"base_sha"`
	HeadSHA  string         `json:"head_sha"`
	Fork     bool           `json:"fork"`
}

// safety: AppFacts is server-populated only after HMAC verification and replay-key dedup.
// No current-head lookup changes these facts, including on a retry of an older SHA.
type AppFacts struct {
	Event             string    `json:"event,omitempty"`
	Action            string    `json:"action,omitempty"`
	DeliveryKey       string    `json:"delivery_key"`
	InstallationID    int64     `json:"installation_id"`
	RepositoryID      int64     `json:"repository_id"`
	Repository        string    `json:"repository,omitempty"`
	Ref               string    `json:"ref"`
	SHA               string    `json:"sha"`
	DefaultBranch     string    `json:"default_branch"`
	DefaultBranchPush bool      `json:"default_branch_push"`
	VerifiedAt        time.Time `json:"verified_at"`
}

// safety: Git pins checkout to the sealed SHA, never the later head of Ref.
type Git struct {
	Repository    Repository       `json:"repository"`
	Ref           string           `json:"ref"`
	SHA           string           `json:"sha"`
	DefaultBranch Optional[string] `json:"default_branch"`
	// RepositoryName is GitHub's owner/name for the repository, in GitHub's case, from
	// the App lookup that proved its id when a schedule fired or a source was fetched.
	RepositoryName Optional[string]   `json:"repository_name"`
	App            Optional[AppFacts] `json:"app"`
}

// safety: EnvSnapshot persists only names, a salt and a salted digest; values remain in private host storage.
type EnvSnapshot struct {
	Names  []string `json:"names"`
	Salt   string   `json:"salt,omitempty"`
	Digest Hash     `json:"digest"`
}

// safety: Source records acquisition intent without embedding source credentials.
type Source struct {
	RequestedRef      string           `json:"requested_ref,omitempty"`
	Ref               string           `json:"ref"`
	Entrypoint        string           `json:"entrypoint"`
	BundleDigest      Optional[string] `json:"bundle_digest"`
	Location          SourceLocation   `json:"location"`
	WorkingTree       bool             `json:"working_tree,omitempty"`
	CommittedCheckout bool             `json:"committed_checkout,omitempty"`
	// NoBincache is written by v0.99.0; read and ignored.
	NoBincache bool `json:"no_bincache,omitempty"`
	// HashAllFiles is written by v0.99.0; read and ignored.
	HashAllFiles bool `json:"hash_all_files,omitempty"`

	// UncommittedChanges records that a WorkingTree checkout held staged, unstaged or untracked
	// changes, ignored files aside, when the run was submitted. Runs recorded without it leave it false.
	UncommittedChanges bool `json:"uncommitted_changes,omitempty"`
}

// FetchedFromRemote reports code the host fetches from Location.RemoteURL,
// rather than code the submitter supplied as an upload bundle, a working tree
// or a local checkout.
func (s Source) FetchedFromRemote() bool {
	return s.Location.RemoteURL != "" && !s.BundleDigest.Set && !s.WorkingTree && s.Location.LocalCheckout == ""
}

// SourceLocation preserves acquisition input separately from repository identity and checkout policy.
// RemoteURL is credential-free. LocalCheckout is permitted only in its machine-local store.
// PipelineDir is checkout-relative and cannot escape the checkout. Git.SHA pins remote execution.
// Intake verifies the location belongs to Git.Repository before sealing or releasing source authority.
type SourceLocation struct {
	RemoteURL     string `json:"remote_url,omitempty"`
	LocalCheckout string `json:"local_checkout,omitempty"`
	PipelineDir   string `json:"pipeline_dir"`
}

// safety: Lineage records retriers separately from immutable original actor and git facts.
// RootRunID bounds structural nesting and descendant counts.
type Lineage struct {
	Detached      bool            `json:"detached,omitempty"`
	RepoInherited bool            `json:"repo_inherited,omitempty"`
	ParentRunID   string          `json:"parent_run_id"`
	RootRunID     string          `json:"root_run_id,omitempty"`
	ParentJobID   string          `json:"parent_job_id"`
	RetryOf       string          `json:"retry_of"`
	Retrier       Optional[Actor] `json:"retrier"`
	RetryReason   string          `json:"retry_reason,omitempty"`
}

// safety: Layer names the source to report when an explicit setting is invalid.
type Layer string

const (
	LayerFlag            Layer = "flag"
	LayerEnv             Layer = "env"
	LayerSealed          Layer = "sealed_spec"
	LayerProjectPipeline Layer = "project_pipeline"
	LayerProjectDefaults Layer = "project_defaults"
	LayerCode            Layer = "pipeline_code"
	LayerMachine         Layer = "machine"
	LayerDefault         Layer = "default"
	LayerOperatorTeam    Layer = "operator.team"
	LayerOperatorGlobal  Layer = "operator.global"
)

// safety: SettingOrigin allows C4 errors to name source, file, key and line.
type SettingOrigin struct {
	Layer Layer  `json:"layer"`
	File  string `json:"file"`
	Key   string `json:"key"`
	Line  int    `json:"line,omitempty"`
}

// safety: Setting retains presence and origin without resolving precedence in this package.
type Setting[T any] struct {
	Optional[T]
	Origin SettingOrigin `json:"origin"`
}

// PauseSelection keeps each pause control's presence and origin at intake.
type PauseSelection struct {
	Before    Setting[[]string] `json:"before"`
	After     Setting[[]string] `json:"after"`
	OnFailure Setting[bool]     `json:"on_failure"`
}

// CheckoutPolicy preserves the C3 policy and each field's winning origin.
// Origins uses full_history, depth, tags, submodules and lfs; every present field has one.
type CheckoutPolicy struct {
	Policy  nodewire.SourceSpec      `json:"policy"`
	Origins map[string]SettingOrigin `json:"origins"`
}

// JobExecutionSettings is frozen independently of the declaration used for code reconstruction.
// An unset timeout means no job-specific bound; owner deadlines remain independent.
type JobExecutionSettings struct {
	Concurrency       []Concurrency          `json:"concurrency"`
	Timeout           Setting[time.Duration] `json:"timeout"`
	NoProgressTimeout Setting[time.Duration] `json:"no_progress_timeout"`
	ApprovalWait      Setting[time.Duration] `json:"approval_wait"`
	Retry             Setting[int]           `json:"retry"`
	RetryBackoff      Setting[time.Duration] `json:"retry_backoff"`
	MemoTTL           Setting[time.Duration] `json:"memo_ttl"`
	Requires          Setting[[]string]      `json:"requires"`
	Prefers           Setting[[]string]      `json:"prefers"`
	// Cores is the job's declared core request; zero leaves local admission's default.
	Cores float64 `json:"cores,omitempty"`
	// MemoryBytes is the job's declared memory request; zero reserves none.
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
}

// GuardDeclarations contains author predicates before evaluation adds a verdict.
type GuardDeclarations struct {
	When   []string `json:"when"`
	Unless []string `json:"unless"`
}

// CheckoutLayer contains only author settings, never startup controls or credentials.
// C4's source table still decides which fields each layer may set. Unsupported fields
// are refused rather than promoted to a higher-precedence source through their Origin.
type CheckoutLayer struct {
	Args     Setting[map[string]Setting[string]] `json:"args"`
	Guards   Setting[GuardDeclarations]          `json:"guards"`
	Requires Setting[[]string]                   `json:"requires"`
	Prefers  Setting[[]string]                   `json:"prefers"`
	Profile  Setting[string]                     `json:"profile"`
}

// CheckoutDeclarations preserves both checkout layers before any precedence merge.
// Origins are diagnostic evidence, not source authority. Pipeline and Defaults assign
// their source structurally. File is checkout-relative; absence keeps both layers unset.
type CheckoutDeclarations struct {
	Version  int           `json:"version"`
	File     string        `json:"file"`
	Pipeline CheckoutLayer `json:"pipeline"`
	Defaults CheckoutLayer `json:"defaults"`
}

// CheckoutDeclarationsVersion identifies the restricted declaration format in both transports and seals.
const CheckoutDeclarationsVersion = 1

// RunnerSelection records the requested route without granting runner identity or pool access.
// Kind is any, name, label, here or github-actions; Value is present only for name and label.
type RunnerSelection struct {
	Kind  RunnerSelectionKind `json:"kind"`
	Value string              `json:"value"`
}

// RunnerSelectionKind preserves here as an explicit intake request for C2's run-bound award.
type RunnerSelectionKind string

const (
	RunnerAny   RunnerSelectionKind = "any"
	RunnerName  RunnerSelectionKind = "name"
	RunnerLabel RunnerSelectionKind = "label"
	RunnerHere  RunnerSelectionKind = "here"
	// RunnerActions selects a GitHub Actions owner; intake accepts it only from App configuration or a parent sealed with it.
	RunnerActions RunnerSelectionKind = "github-actions"
)

// safety: Options carries request winners and resolved values without zero-as-default rules.
type Options struct {
	Runner                Setting[RunnerSelection] `json:"runner"`
	Priority              Setting[int]             `json:"priority"`
	AdmissionClass        Setting[string]          `json:"admission_class"`
	ClaimWait             Setting[time.Duration]   `json:"claim_wait"`
	OwnerExecutionTimeout Setting[time.Duration]   `json:"owner_execution_timeout"`
	Checkout              Setting[CheckoutPolicy]  `json:"checkout"`
	Requires              Setting[[]string]        `json:"requires"`
	Prefers               Setting[[]string]        `json:"prefers"`
	StartAt               Setting[string]          `json:"start_at"`
	StopAt                Setting[string]          `json:"stop_at"`
	Only                  Setting[string]          `json:"only"`
	DryRun                Setting[bool]            `json:"dry_run"`
	NoMemo                Setting[bool]            `json:"no_memo"`
	AllowRisk             Setting[[]string]        `json:"allow_risk"`
	Workers               Setting[int]             `json:"workers"`
	Output                Setting[string]          `json:"output"`
	Pause                 Setting[PauseSelection]  `json:"pause"`
	PauseTimeout          Setting[time.Duration]   `json:"pause_timeout"`
	Debug                 Setting[bool]            `json:"debug"`
	Publish               Setting[string]          `json:"publish"`
	CacheFrom             Setting[string]          `json:"cache_from"`
	SubmitEnvAllow        Setting[[]string]        `json:"submit_env_allow"`
	RepoLocation          Setting[string]          `json:"repo_location"`
	Profile               Setting[string]          `json:"profile"`
	JobDefaults           JobExecutionSettings     `json:"job_defaults"`
}

// Ceilings is the operator bounds sealed with a request.
type Ceilings struct {
	Priority                Setting[int]                   `json:"priority"`
	OwnerExecutionTimeout   Setting[time.Duration]         `json:"owner_execution_timeout"`
	ClaimWait               Setting[time.Duration]         `json:"claim_wait"`
	Retry                   Setting[int]                   `json:"retry"`
	MemoTTL                 Setting[time.Duration]         `json:"memo_ttl"`
	AllowedAdmissionClasses Setting[[]string]              `json:"allowed_admission_classes"`
	AllowedSources          Setting[[]nodewire.SourceSpec] `json:"allowed_sources"`
}

// ExecutionSettings contains one sealed winner set for each declared job ID.
// Expansions store additional job settings on their node rows without changing this seal.
type ExecutionSettings struct {
	Concurrency []Concurrency                   `json:"concurrency"`
	Options     Options                         `json:"options"`
	Jobs        map[string]JobExecutionSettings `json:"jobs"`
}

// Concurrency contains resolved author policy; the store derives its scoped key.
// Nil timeout preserves the retained unbounded wait meaning, never an implicit zero.
type Concurrency struct {
	Group          string `json:"group"`
	Scope          string `json:"scope"`
	Capacity       int    `json:"capacity"`
	Cost           int    `json:"cost"`
	OnLimit        string `json:"on_limit"`
	QueueTimeoutMS *int64 `json:"queue_timeout_ms,omitempty"`
}

// safety: Request is submitted to the one intake transaction on every placement.
// App facts and authority references are derived by intake, not trusted from JSON; pool access is
// decided at each use from current access rules, never sealed.
// Raw requested argument values are restricted execution inputs, not a display document.
// SecretArgs is unset before describe. Display must then redact every requested value.
type Request struct {
	// Concurrency enrolls this invocation in a bounded group at run admission.
	Concurrency *RunConcurrency `json:"concurrency,omitempty"`
	// SourceCredentialVerified carries a controller's schedule lookup into intake; it never crosses the wire or persists.
	SourceCredentialVerified bool            `json:"-"`
	SourceUnverifiedReason   string          `json:"-"`
	LocalForeground          bool            `json:"local_foreground,omitempty"`
	Hook                     Hook            `json:"hook,omitempty"`
	Burst                    *BurstPlacement `json:"burst,omitempty"`
	// Placement is server-derived from the verified default-branch configuration
	// of a repository-proven run; intake discards any submitted value.
	Placement         *RepositoryPlacement  `json:"placement,omitempty"`
	Version           int                   `json:"version"`
	Team              string                `json:"team"`
	Pipeline          string                `json:"pipeline"`
	Mode              IntakeMode            `json:"mode"`
	Origin            Origin                `json:"origin"`
	Dispatch          Dispatch              `json:"dispatch"`
	Reason            string                `json:"reason,omitempty"`
	RequestID         string                `json:"request_id,omitempty"`
	LocalSecretNames  []string              `json:"local_secret_names,omitempty"`
	SecretArgs        Optional[[]string]    `json:"secret_args"`
	RequestedArgs     map[string]string     `json:"requested_args"`
	Git               Git                   `json:"git"`
	Actor             Actor                 `json:"actor"`
	PullRequest       Optional[PullRequest] `json:"pull_request"`
	Source            Source                `json:"source"`
	Lineage           Lineage               `json:"lineage"`
	EnvironmentSource EnvironmentSource     `json:"environment_source,omitempty"`
	Env               EnvSnapshot           `json:"env"`
	Options           Options               `json:"options"`
	ExecutionLocation string                `json:"execution_location"`
	// OriginMachine names the personal machine whose credential intake verified for the submitter; requests cannot set it.
	OriginMachine string `json:"origin_machine,omitempty"`
	// Agent names the coding agent that started the run on the actor's behalf, such as claude-code:land-agent.
	// The requester declares it; it is display-only and never grants or limits authority.
	Agent string `json:"agent,omitempty"`
}

// safety: IntakeFacts are server-derived, with opaque authority IDs resolved only by C2.
type IntakeFacts struct {
	RunID        string
	AdmittedAt   time.Time
	AuthorityRef capability.AuthorityRef
	Ceilings     Ceilings
	Provenance   Provenance
}

// safety: SealedRequest is immutable at intake, even when later settings resolve from code.
type SealedRequest struct {
	Version      int                     `json:"version"`
	Request      Request                 `json:"request"`
	RunID        string                  `json:"run_id"`
	AdmittedAt   time.Time               `json:"admitted_at"`
	AuthorityRef capability.AuthorityRef `json:"authority_ref"`
	Ceilings     Ceilings                `json:"ceilings"`
	Provenance   Provenance              `json:"provenance"`
	// ProofEligible is Request.ProofEligible at intake.
	ProofEligible bool `json:"proof_eligible,omitempty"`
	Hash          Hash `json:"hash"`
}

// safety: DefaultBranchSource limits discovery to App facts or the acquired origin HEAD.
type DefaultBranchSource string

const (
	DefaultBranchApp        DefaultBranchSource = "app"
	DefaultBranchOriginHEAD DefaultBranchSource = "origin_head"
)

// safety: Guards preserves refusal evidence so a rejected run seals the same inputs as a plan.
type Guards struct {
	When   []string `json:"when"`
	Unless []string `json:"unless"`
	Passed bool     `json:"passed"`
	Reason string   `json:"reason"`
}

// CodeName is the sealed answer of internal/builtcode.
// Exactly one of Name and Unknown is set. Measure is set with Name.
type CodeName struct {
	Name    string `json:"name,omitempty"`
	Unknown string `json:"unknown,omitempty"`
	Measure string `json:"measure,omitempty"`
	// Host is the build line of the measured program: its Go version, platform, tags and GO settings. It chooses the wording of Check's message.
	Host string `json:"host,omitempty"`
}

// Reasons for runs that were never measured.
const (
	CodeBeforeNaming = "the run's plan was sealed before code was named"
	CodeEndedEarly   = "the run ended before its code was named"
)

// Columns returns the name and the reason; one is empty.
func (c *CodeName) Columns() (name, unknown string) {
	if c == nil {
		return "", CodeBeforeNaming
	}
	return c.Name, c.Unknown
}

// safety: Resolved contains checkout-derived facts and C4-resolved settings for seal point two.
// SecretArgs must be present (an empty, non-nil list means none) after describe.
// It includes every secret classification already sealed at intake. Describe may add
// classifications but cannot declassify a requested value or expose it through display.
// Raw Args remain available for execution, retries and masking, never direct display.
type Resolved struct {
	ArgumentDeclarations []nodewire.ArgumentDescription `json:"argument_declarations,omitempty"`
	// Engine pins the portable verified release identity; executors resolve their own platform asset.
	Engine              engineid.Identity   `json:"engine"`
	Code                *CodeName           `json:"code,omitempty"`
	Args                map[string]string   `json:"args"`
	SecretArgs          []string            `json:"secret_args"`
	SecretRegistration  SecretRegistration  `json:"secret_registration"`
	SecretNames         []string            `json:"secret_names"`
	OptionalSecretNames []string            `json:"optional_secret_names,omitempty"`
	Entrypoint          string              `json:"entrypoint"`
	DefaultBranch       Optional[string]    `json:"default_branch"`
	DefaultBranchSource DefaultBranchSource `json:"default_branch_source"`
	Guards              Guards              `json:"guards"`
	Settings            ExecutionSettings   `json:"settings"`
	Env                 EnvSnapshot         `json:"env"`
}

// SecretValue preserves a discovered default and its argument grammar.
type SecretValue struct {
	Raw  string `json:"raw"`
	List bool   `json:"list,omitempty"`
}

// SecretRegistration is the only source of accepted-run mask registrations.
// Defaults holds discovered literal inputs, including defaults from every
// pipeline and values classified by a generator. ListArgs identifies selected
// arguments parsed as []string; Values is the sealed, normalized projection.
type SecretRegistration struct {
	Version  int           `json:"version"`
	Defaults []SecretValue `json:"defaults,omitempty"`
	ListArgs []string      `json:"list_args,omitempty"`
	Values   []string      `json:"values,omitempty"`
}

// safety: Spec binds both seals and the accepted plan hash as the one host input.
type Spec struct {
	Declarations CheckoutDeclarations `json:"declarations"`
	Version      int                  `json:"version"`
	Request      SealedRequest        `json:"request"`
	Resolved     Resolved             `json:"resolved"`
	PlanHash     Hash                 `json:"plan_hash"`
	Hash         Hash                 `json:"hash"`
	SealedAt     time.Time            `json:"sealed_at"`
}

// safety: SealInput accepts raw plan bytes already validated by C3's ValidatePlan.
// The store performs that validation and C4 ceiling checks in its acceptance transaction.
// Declarations is the exact author-only projection used to recompute Resolved, not submitted winners.
type SealInput struct {
	Declarations CheckoutDeclarations
	Request      SealedRequest
	Resolved     Resolved
	Plan         json.RawMessage
	Now          time.Time
}

// safety: RetryInput carries source code and inputs with the authenticated retrier.
type RetryInput struct {
	Request     SealedRequest
	Spec        Optional[Spec]
	Plan        json.RawMessage
	Retrier     Actor
	SourceRunID string
	Reason      string
}

// safety: RetrySnapshot keeps the source's sealed identity whole, including the writer whose cache scope
// the retry reads and writes; the retrier is recorded only in Lineage.
type RetrySnapshot struct {
	Request SealedRequest
	Spec    Optional[Spec]
	Plan    json.RawMessage
	Lineage Lineage
}

// safety: Context provides trusted execution inputs on every placement.
// It may contain secret argument values and must not be rendered or logged.
type Context struct {
	Args        map[string]string
	Git         Git
	Actor       Actor
	PullRequest Optional[PullRequest]
	Source      Source
	Lineage     Lineage
	DryRun      bool
}

// RedactedArgValue matches the masker so displays never expose secret argument values.
const RedactedArgValue = "***"

// safety: Display is a separate safe projection, because serializing Spec exposes execution inputs.
// Hashes and env digests are omitted because deterministic hashes can reveal guessed secret values.
type Display struct {
	ProofEligible bool                  `json:"proof_eligible"`
	TrustClass    TrustClass            `json:"trust_class,omitempty"`
	Pipeline      string                `json:"pipeline"`
	RequestedArgs map[string]string     `json:"requested_args"`
	Args          map[string]string     `json:"args"`
	SecretArgs    []string              `json:"secret_args"`
	Git           Git                   `json:"git"`
	Actor         Actor                 `json:"actor"`
	Agent         string                `json:"agent,omitempty"`
	PullRequest   Optional[PullRequest] `json:"pull_request"`
	Lineage       Lineage               `json:"lineage"`
	EnvNames      []string              `json:"env_names"`
	Reproducer    []string              `json:"reproducer"`

	// UncommittedChanges mirrors Source.UncommittedChanges; such a run cannot be retried.
	UncommittedChanges bool `json:"uncommitted_changes,omitempty"`
}
