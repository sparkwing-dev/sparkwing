// Package controllerwire owns the fetched-engine/controller HTTP contract.
package controllerwire

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/engineid"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// CreateRunRequest carries user input; authenticated authority and App facts are server-derived.
type CreateRunRequest struct {
	SubmittedEnv   map[string][]byte `json:"submitted_env,omitempty"`
	Request        runspec.Request   `json:"request"`
	IdempotencyKey string            `json:"idempotency_key"`
	LocalSecrets   map[string]string `json:"local_secrets,omitempty"`
	// OriginMachine is a short-lived proof that the submitter holds this machine's runner credential, bound to the
	// request's idempotency key; it never carries the credential itself.
	OriginMachine string `json:"origin_machine,omitempty"`
	// Hook is the managed Git hook that started a local run; it travels as [HookHeader].
	Hook runspec.Hook `json:"-"`
	// UncommittedChanges is Request.Source.UncommittedChanges in transit; it travels as [UncommittedChangesHeader].
	UncommittedChanges bool `json:"-"`
}

// UncommittedChangesHeader is "true" on the intake of a run whose checkout has
// uncommitted changes. It leaves the body as it was, so a controller that does
// not know the fact admits the run without it.
const UncommittedChangesHeader = "X-Sparkwing-Uncommitted-Changes"

// HookHeader carries the managed hook on intake and the sealed hook on plan
// submission without changing either body, so a controller or runner that does
// not know hooks keeps the run's ordinary class.
const HookHeader = "X-Sparkwing-Gate-Hook"

// CreateRunResponse returns the accepted run and any first-intake here bearer.
type CreateRunResponse struct {
	RunID      string          `json:"run_id"`
	Number     int64           `json:"number"`
	Inputs     runspec.Display `json:"inputs"`
	RequestID  string          `json:"request_id,omitempty"`
	WriteScope string          `json:"write_scope"`
	Here       bool            `json:"here"`
	// HereBearer is issued once and retained privately for resume.
	HereBearer string `json:"here_bearer,omitempty"`
	Replayed   bool   `json:"replayed"`
}

// PlanSubmission proposes checkout declarations, resolved settings and a plan for store acceptance.
type PlanSubmission struct {
	Declarations runspec.CheckoutDeclarations `json:"declarations"`
	Resolved     runspec.Resolved             `json:"resolved"`
	Plan         json.RawMessage              `json:"plan"`
	// Hook is the sealed hook the planner resolved settings with; it travels as [HookHeader].
	// A plan without it came from a runner that predates hooks.
	Hook runspec.Hook `json:"-"`
}

// CompactExchangeHeader negotiates a sealed job projection for a hosted Pod.
const CompactExchangeHeader = "X-Sparkwing-Compact-Exchange"

// CompactExchangeRootHeader binds a private startup omission to the stored job seal root.
const CompactExchangeRootHeader = "X-Sparkwing-Compact-Exchange-Root"

type PlanAccepted struct {
	JobSeal            *runspec.JobSeal  `json:"job_seal,omitempty"`
	Spec               runspec.Spec      `json:"spec"`
	Plan               json.RawMessage   `json:"plan"`
	PlanHash           runspec.Hash      `json:"plan_hash"`
	AcceptedGeneration int64             `json:"-"`
	Replayed           bool              `json:"replayed"`
	Notices            []engineid.Notice `json:"notices"`
}

// RunnerMaxConcurrentHeader reports configured runner capacity without changing the claim body.
const RunnerMaxConcurrentHeader = "X-Sparkwing-Max-Concurrent"

// NodeExitedAtHeader carries the observed process exit without changing the node command body.
const NodeExitedAtHeader = "X-Sparkwing-Exited-At"

// NodeAdmittedAtHeader carries the time a started attempt stopped waiting for its machine.
const NodeAdmittedAtHeader = "X-Sparkwing-Admitted-At"

// NodeBodySkippedHeader carries executor evidence through the private host transport.
const NodeBodySkippedHeader = "X-Sparkwing-Body-Skipped"

// ClaimSourceFormatHeader lets a launcher opt in to the compact source award.
const ClaimSourceFormatHeader = "X-Sparkwing-Claim-Source-Format"

const ClaimSourceFormatV1 = "v1"

// ClaimRequest proposes selectors, labels and free capacity for a server-authorized award.
type ClaimRequest struct {
	CompactSource bool `json:"-"`
	// MaxConcurrent reports configured capacity for inventory; it grants no slots.
	MaxConcurrent      int                   `json:"-"`
	FreeSlots          *int                  `json:"free_slots,omitempty"`
	OS                 string                `json:"os,omitempty"`
	Arch               string                `json:"arch,omitempty"`
	RunnerVersion      string                `json:"runner_version"`
	Kinds              []capability.UnitKind `json:"kinds"`
	Labels             []string              `json:"labels"`
	JobNamespace       string                `json:"job_namespace,omitempty"`
	ExcludedTeamLabels []string              `json:"excluded_team_labels,omitempty"`
	RunID              string                `json:"run_id,omitempty"`
	JobID              string                `json:"job_id,omitempty"`
	// Kubernetes reports that the runner runs in a Kubernetes pod.
	Kubernetes bool `json:"kubernetes,omitempty"`
	// Wait is how long an empty claim may wait for work; it travels as [ClaimWaitHeader].
	Wait time.Duration `json:"-"`
}

// BootstrapSource carries accepted checkout metadata for a hosted node bootstrap award.
type BootstrapSource struct {
	RepoKey           string                 `json:"repo_key"`
	RemoteURL         string                 `json:"remote_url"`
	SHA               string                 `json:"sha"`
	PipelineSHA       string                 `json:"pipeline_sha"`
	CommittedCheckout bool                   `json:"committed_checkout"`
	DefaultBranch     string                 `json:"default_branch"`
	LocalCheckout     string                 `json:"local_checkout"`
	PipelineDir       string                 `json:"pipeline_dir"`
	Checkout          runspec.CheckoutPolicy `json:"checkout"`
	Engine            *engineid.Identity     `json:"engine"`
	NoBincache        bool                   `json:"no_bincache"`
	HashAllFiles      bool                   `json:"hash_all_files"`
	BundleDigest      string                 `json:"bundle_digest"`
}

// ClaimedUnit carries the one-time private execution award over authenticated transport.
type ClaimedUnit struct {
	BootstrapSource        *BootstrapSource              `json:"bootstrap_source,omitempty"`
	SubmittedEnv           map[string][]byte             `json:"submitted_env,omitempty"`
	OwnerMachine           bool                          `json:"owner_machine,omitempty"`
	CloudUpsizeEnabled     bool                          `json:"cloud_upsize_enabled"`
	CloudResources         *match.Resources              `json:"cloud_resources,omitempty"`
	Unit                   capability.UnitKind           `json:"unit"`
	Purpose                capability.AwardPurpose       `json:"purpose"`
	Delivery               capability.DeliveryPurpose    `json:"delivery"`
	UnitID                 string                        `json:"unit_id"`
	RunID                  string                        `json:"run_id"`
	JobID                  string                        `json:"job_id,omitempty"`
	Binding                capability.Binding            `json:"binding"`
	Capability             string                        `json:"capability"`
	Runner                 nodewire.RunnerIdentity       `json:"runner"`
	Request                runspec.SealedRequest         `json:"request"`
	Accepted               *PlanAccepted                 `json:"accepted,omitempty"`
	Execution              *runspec.JobExecutionSettings `json:"execution,omitempty"`
	LeaseExpiresAt         time.Time                     `json:"lease_expires_at"`
	OwnerDeadline          *time.Time                    `json:"owner_deadline,omitempty"`
	AttemptDeadline        *time.Time                    `json:"attempt_deadline,omitempty"`
	ParentCapabilityExpiry *time.Time                    `json:"parent_capability_expiry,omitempty"`
	SourceGeneration       int64                         `json:"source_generation,omitempty"`
	Engine                 *engineid.Identity            `json:"engine,omitempty"`
}

type ClaimResponse struct {
	// PollAfter carries transport advice locally; it is not part of the JSON envelope.
	PollAfter time.Duration `json:"-"`
	// Held reports an empty answer that already waited for work; it travels as [ClaimHeldHeader].
	Held  bool         `json:"-"`
	Claim *ClaimedUnit `json:"claim,omitempty"`
}

// LauncherCapacityObservation reports demand without an execution placement.
type LauncherCapacityObservation struct {
	Award        capability.LeaseRef `json:"award"`
	Unconfigured bool                `json:"unconfigured,omitempty"`
	// Unavailable reports that the Cloud budget breaker refuses new job nodes.
	Unavailable bool `json:"unavailable,omitempty"`
	// Ceiling is the launcher's resource ceiling when an unconfigured request exceeded it.
	Ceiling *match.Resources `json:"ceiling,omitempty"`
}

// LauncherSyncResponseFormatHeader requests a versioned compact representation
// for matched Cloud work-node activations in LauncherSyncResponse without
// changing LauncherSyncRequest JSON.
const LauncherSyncResponseFormatHeader = "X-Sparkwing-Launcher-Sync-Format"

// LauncherSyncActivationCompactV1 selects the compact activated_v1 decision
// representation for matched Cloud work-node activations.
const LauncherSyncActivationCompactV1 = "activation-v1"

// LauncherSyncRequest reconciles Jobs and node reservations against the launcher's awards.
type LauncherSyncRequest struct {
	// CompactActivations opts into LauncherSyncActivationCompactV1 via LauncherSyncResponseFormatHeader.
	CompactActivations bool                             `json:"-"`
	WarmPools          map[string]int64                 `json:"warm_pools,omitempty"`
	Observed           []capability.LauncherObservation `json:"observed"`
	Capacity           []LauncherCapacityObservation    `json:"capacity,omitempty"`
	Activations        []capability.LauncherActivation  `json:"activations,omitempty"`
	Preparing          []capability.LeaseRef            `json:"preparing,omitempty"`
}

// LauncherPreparation carries a bootstrap fence and its committed lease deadline.
type LauncherPreparation struct {
	capability.LeaseRef
	ExpiresAt time.Time `json:"expires_at"`
}

// LauncherActivatedWorkV1 carries a compact live Cloud work-node decision for a
// validated activation matched in the same LauncherSyncRequest. It excludes
// credentials, engine, source, plan, spec and upsize policy.
type LauncherActivatedWorkV1 struct {
	Award                  capability.LeaseRef `json:"award"`
	Team                   string              `json:"team"`
	RunID                  string              `json:"run_id"`
	JobID                  string              `json:"job_id"`
	Attempt                int64               `json:"attempt"`
	OwnerDeadline          *time.Time          `json:"owner_deadline,omitempty"`
	AttemptDeadline        *time.Time          `json:"attempt_deadline,omitempty"`
	ParentCapabilityExpiry *time.Time          `json:"parent_capability_expiry,omitempty"`
	LeaseExpiresAt         time.Time           `json:"lease_expires_at"`
	CloudResources         match.Resources     `json:"cloud_resources"`
}

// ValidCompactResources reports whether a compact Cloud allocation has positive
// finite cores and positive memory bytes.
func ValidCompactResources(r match.Resources) bool {
	return !math.IsNaN(r.Cores) && !math.IsInf(r.Cores, 0) && r.Cores > 0 && r.MemoryBytes > 0
}

// Validate checks a compact Cloud work-node activation decision.
func (a LauncherActivatedWorkV1) Validate() error {
	if a.Award.Kind != capability.UnitNode || a.Award.ID == "" || a.Award.Holder == "" || a.Award.Generation <= 0 {
		return errors.New("compact launcher activation requires a complete work-node fence")
	}
	if a.Team == "" || a.RunID == "" || a.JobID == "" {
		return errors.New("compact launcher activation requires team, run and job identity")
	}
	if a.Attempt < 0 {
		return errors.New("compact launcher activation requires a nonnegative attempt")
	}
	if a.LeaseExpiresAt.IsZero() {
		return errors.New("compact launcher activation requires a live lease expiry")
	}
	if !ValidCompactResources(a.CloudResources) {
		return errors.New("compact launcher activation requires positive finite CPU and positive memory")
	}
	return nil
}

// LauncherSyncResponse carries execution inputs and retired award fences without bearers.
type LauncherSyncResponse struct {
	Deferred    []capability.LeaseRef     `json:"deferred,omitempty"`
	Prepared    []LauncherPreparation     `json:"prepared,omitempty"`
	ActivatedV1 []LauncherActivatedWorkV1 `json:"activated_v1,omitempty"`
	Awards      []ClaimedUnit             `json:"awards"`
	Retired     []capability.LeaseRef     `json:"retired"`
}

// ExchangeResponse returns the original unit with its exchanged in-memory authority once.
type ExchangeResponse struct {
	Claim ClaimedUnit `json:"claim"`
}

// RenewalRequest reports activity, never a replacement holder or generation.
type RenewalRequest struct {
	LocalSecrets map[string]string `json:"local_secrets,omitempty"`
	Executing    bool              `json:"executing"`
}

// RenewalResponse carries liveness, cancellation and watch state for every unit keeper.
type RenewalResponse struct {
	ExpiresAt       time.Time `json:"expires_at"`
	CancelRequested bool      `json:"cancel_requested"`
	CancelReason    string    `json:"cancel_reason,omitempty"`
	Watched         bool      `json:"watched"`
	WatchedJobs     []string  `json:"watched_jobs"`
}

// JobResult references authorized records, so a raw digest cannot grant reachability.
type JobResult struct {
	MaskedError string               `json:"masked_error,omitempty"`
	Outcome     string               `json:"outcome"`
	Reason      string               `json:"reason,omitempty"`
	Failure     *nodewire.JobFailure `json:"failure,omitempty"`
	ExitCode    *int                 `json:"exit_code,omitempty"`
	Output      *blob.RecordKey      `json:"output,omitempty"`
	Manifest    *blob.RecordKey      `json:"manifest,omitempty"`
}

// JobTransitionRequest carries a transition and the observed source attempt without caller authority.
type JobTransitionRequest struct {
	Publication   *runspec.PublishedAttempt `json:"publication,omitempty"`
	To            string                    `json:"to"`
	Cause         string                    `json:"cause"`
	SourceAttempt *int64                    `json:"source_attempt,omitempty"`
	Result        *JobResult                `json:"result,omitempty"`
	RetryAt       *time.Time                `json:"retry_at,omitempty"`
}

type Applied struct {
	Outcome         string `json:"outcome,omitempty"`
	Reason          string `json:"reason,omitempty"`
	Replayed        bool   `json:"replayed"`
	CancelRequested bool   `json:"cancel_requested"`
	StateSeq        int64  `json:"state_seq"`
	Generation      int64  `json:"generation"`
	Attempt         int64  `json:"attempt"`
}

// ExpansionSubmission carries one expansion body or failure under its source generation.
type ExpansionSubmission struct {
	SourceGeneration int64                      `json:"source_generation"`
	Body             json.RawMessage            `json:"body,omitempty"`
	Registration     runspec.SecretRegistration `json:"registration,omitempty"`
	Failure          *apierr.Error              `json:"failure,omitempty"`
}

type ExpandedJob struct {
	Job       nodewire.JobSpec             `json:"job"`
	SpecHash  string                       `json:"spec_hash"`
	Execution runspec.JobExecutionSettings `json:"execution"`
	Current   ExecutionJob                 `json:"current"`
}

type ExpansionAccepted struct {
	SourceGeneration int64         `json:"source_generation"`
	State            string        `json:"state"`
	BodyHash         string        `json:"body_hash"`
	Jobs             []ExpandedJob `json:"jobs"`
	Replayed         bool          `json:"replayed"`
}

// ReuseSource proposes a persisted source; its outcome is never caller-supplied.
type ReuseSource struct {
	Policy  string                    `json:"policy"`
	Attempt runspec.AttemptIdentity   `json:"attempt"`
	Result  *MaterializedResultSource `json:"result,omitempty"`
}

// MaterializedResultSource names a committed terminal result independently of execution attempts.
type MaterializedResultSource struct {
	RunID    string `json:"run_id"`
	JobID    string `json:"job_id"`
	StateSeq int64  `json:"state_seq"`
}

// ReconcileAwardRequestHeader asks for a lease fence in place of a full execution award.
const ReconcileAwardRequestHeader = "X-Sparkwing-Reconcile-Award-Format"

// ReconcileAwardResponseHeader reports the format the controller sent.
const ReconcileAwardResponseHeader = "X-Sparkwing-Reconcile-Award"

// ReconcileFenceFormat identifies the fence-only reconcile award.
const ReconcileFenceFormat = "fence-v1"

type ReconcileRequest struct {
	FenceOnly       bool         `json:"-"`
	Policy          string       `json:"policy"`
	Source          *ReuseSource `json:"source,omitempty"`
	MaterializeOnly bool         `json:"materialize_only,omitempty"`
}

type ReconcileResponse struct {
	Kind   string          `json:"kind"`
	Job    ExecutionJob    `json:"job"`
	Claim  *ClaimedUnit    `json:"claim,omitempty"`
	Fence  *ReconcileFence `json:"fence,omitempty"`
	Source *ReuseSource    `json:"source,omitempty"`
}

// ReconcileFence carries the private bearer and lease binding for an owner's self-claim.
type ReconcileFence struct {
	Unit           capability.UnitKind `json:"unit"`
	RunID          string              `json:"run_id"`
	JobID          string              `json:"job_id"`
	Binding        capability.Binding  `json:"binding"`
	Capability     string              `json:"capability"`
	LeaseExpiresAt time.Time           `json:"lease_expires_at"`
}

// ExecutionJob carries private persisted state for a live owner or awarded executor.
type ExecutionJob struct {
	JobDetail
	OutputRecord          *blob.RecordKey              `json:"output_record,omitempty"`
	ManifestRecord        *blob.RecordKey              `json:"manifest_record,omitempty"`
	Spec                  json.RawMessage              `json:"spec"`
	SpecHash              string                       `json:"spec_hash"`
	Execution             runspec.JobExecutionSettings `json:"execution"`
	ClaimedBy             string                       `json:"claimed_by,omitempty"`
	CapabilityPrefix      string                       `json:"capability_prefix,omitempty"`
	OwnerCapabilityPrefix string                       `json:"owner_capability_prefix,omitempty"`
	ReadyAt               *time.Time                   `json:"ready_at,omitempty"`
	LeaseExpiresAt        *time.Time                   `json:"lease_expires_at,omitempty"`
	ApplicationRetries    int                          `json:"application_retries"`
	Disruptions           int                          `json:"disruptions"`
	ExpansionDigest       string                       `json:"expansion_digest,omitempty"`
}

// AcceptedExpansion retains exact accepted declarations for reconstruction, including empty groups.
type AcceptedExpansion struct {
	SourceJob        string                     `json:"source_job"`
	SourceGeneration int64                      `json:"source_generation"`
	Body             json.RawMessage            `json:"body"`
	BodyHash         string                     `json:"body_hash"`
	Registration     runspec.SecretRegistration `json:"registration,omitempty"`
}

type FinishRequest struct {
	Reason string        `json:"reason,omitempty"`
	Error  *apierr.Error `json:"error,omitempty"`
}

type CancelRequest struct {
	Reason string `json:"reason"`
}

// RetryRequest asks for a new run of a sealed source run. Reason is recorded in the new run's lineage.
// Agent is the requester's self-declared agent label. The controller refuses a retry that
// names an agent without a reason.
type RetryRequest struct {
	IdempotencyKey string    `json:"idempotency_key"`
	Mode           RetryMode `json:"mode"`
	Reason         string    `json:"reason,omitempty"`
	Agent          string    `json:"agent,omitempty"`
}

// RetryMode selects reuse of successful jobs or execution of the complete sealed plan.
type RetryMode string

const (
	RetryFailed RetryMode = "failed"
	RetryAll    RetryMode = "all"
)

// Validate refuses an ambiguous retry before intake can allocate a new run.
func (r RetryRequest) Validate() error {
	if r.Mode != RetryFailed && r.Mode != RetryAll {
		return &apierr.Error{Code: apierr.BadRequest, Message: "retry requires mode failed or all"}
	}
	if r.IdempotencyKey == "" {
		return &apierr.Error{Code: apierr.BadRequest, Message: "retry requires an idempotency key"}
	}
	return nil
}

// JobDetail is a safe status view, not execution authority or a raw job declaration.
type JobDetail struct {
	Reason            string                `json:"reason,omitempty"`
	Annotations       []nodewire.Annotation `json:"annotations,omitempty"`
	ID                string                `json:"id"`
	Status            string                `json:"status"`
	Outcome           string                `json:"outcome,omitempty"`
	StatusDetail      string                `json:"status_detail,omitempty"`
	Error             string                `json:"error,omitempty"`
	Generation        int64                 `json:"generation"`
	Attempt           int64                 `json:"attempt"`
	StateSeq          int64                 `json:"state_seq"`
	Expansion         string                `json:"expansion"`
	StartedAt         *time.Time            `json:"started_at,omitempty"`
	FinishedAt        *time.Time            `json:"finished_at,omitempty"`
	CancelRequestedAt *time.Time            `json:"cancel_requested_at,omitempty"`
	// WaitingSince is set while StatusDetail says what the job waits for: since it became ready, or since it paused
	// when it had already started, or since the wait of its whole run began. WaitedMS is the whole time from ready to start of a job that started.
	WaitingSince *time.Time `json:"waiting_since,omitempty"`
	WaitedMS     *int64     `json:"waited_ms,omitempty"`
	// Needs, Groups, OnFailureOf and Approval come from the job's declaration; only run detail fills them.
	Needs       []string `json:"needs,omitempty"`
	Groups      []string `json:"groups,omitempty"`
	OnFailureOf string   `json:"on_failure_of,omitempty"`
	Approval    bool     `json:"approval,omitempty"`
	// Summary is the masked markdown the job's current attempt wrote outside any step; only run detail fills it.
	Summary string `json:"summary,omitempty"`
}

// WaitingJob returns the longest-waiting job of an unfinished run in which no job is executing, or nil. Such a run
// is running only in name; the run state machine has no waiting state.
func (d RunDetail) WaitingJob() *JobDetail {
	if d.FinishedAt != nil {
		return nil
	}
	var longest *JobDetail
	for i, job := range d.Jobs {
		switch {
		case job.WaitingSince == nil && job.Status == "running":
			return nil
		case job.WaitingSince != nil && (longest == nil || job.WaitingSince.Before(*longest.WaitingSince)):
			longest = &d.Jobs[i]
		}
	}
	return longest
}

type AttemptDetail struct {
	JobID      string     `json:"job_id"`
	Attempt    int64      `json:"attempt"`
	Generation int64      `json:"generation"`
	Outcome    string     `json:"outcome,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Executor   string     `json:"executor"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	// ExecutorName and Location identify the runner that took the attempt.
	ExecutorName string `json:"executor_name,omitempty"`
	Location     string `json:"location,omitempty"`
}

// RunDetail carries safe dashboard, local and remote status projections.
type RunDetail struct {
	Reason            string                    `json:"reason,omitempty"`
	ID                string                    `json:"id"`
	Number            int64                     `json:"number"`
	Team              string                    `json:"team"`
	Status            string                    `json:"status"`
	Failure           string                    `json:"failure,omitempty"`
	StateSeq          int64                     `json:"state_seq"`
	Inputs            runspec.Display           `json:"inputs"`
	Jobs              []JobDetail               `json:"jobs"`
	Attempts          []AttemptDetail           `json:"attempts"`
	Steps             []StepDetail              `json:"steps,omitempty"`
	Logs              []blob.LogSubject         `json:"logs"`
	OwnerClaims       []runstate.OwnerClaimTime `json:"owner_claims,omitempty"`
	CreatedAt         *time.Time                `json:"created_at,omitempty"`
	RunnerSlotWait    *RunnerSlotWait           `json:"runner_slot_wait,omitempty"`
	SealedAt          *time.Time                `json:"sealed_at,omitempty"`
	StartedAt         *time.Time                `json:"started_at,omitempty"`
	FinishedAt        *time.Time                `json:"finished_at,omitempty"`
	CancelRequestedAt *time.Time                `json:"cancel_requested_at,omitempty"`
	Engine            *engineid.Identity        `json:"engine,omitempty"`
	Notices           []engineid.Notice         `json:"notices"`
	// Retry says how a retry run treats its source's jobs; a first run has none.
	Retry *RetryDetail `json:"retry,omitempty"`
}

// RunOutcome is the projection used while an attached local run waits to finish.
type RunOutcome struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// RetryDetail names a retry's mode and jobs whose source results it has materialized.
type RetryDetail struct {
	Mode   string   `json:"mode"`
	Reused []string `json:"reused"`
}

// ScheduleSnapshot carries a consistent scheduling projection for the remote owner.
type ScheduleSnapshot struct {
	RunID           string              `json:"run_id"`
	StoreNow        time.Time           `json:"store_now"`
	CancelRequested bool                `json:"cancel_requested"`
	DryRun          bool                `json:"dry_run"`
	GuardRefusal    string              `json:"guard_refusal,omitempty"`
	SelectionSkips  map[string]string   `json:"selection_skips"`
	Jobs            []ScheduleJob       `json:"jobs"`
	Generators      []ScheduleGenerator `json:"generators"`
	Expansions      []AcceptedExpansion `json:"expansions"`
}

type ScheduleJob struct {
	JobDetail
	Declaration nodewire.JobSpec `json:"declaration"`
	Ready       bool             `json:"ready"`
	Claimed     bool             `json:"claimed"`
}

type ScheduleGenerator struct {
	ID        string   `json:"id"`
	SourceJob string   `json:"source_job"`
	State     string   `json:"state"`
	Members   []string `json:"members"`
}

// Controller is the authenticated fetched-engine API shared by every placement.
type Controller interface {
	CreateRun(context.Context, CreateRunRequest) (CreateRunResponse, error)
	ReadRun(context.Context, string) (RunDetail, error)
	ReadSnapshot(context.Context, string) (ScheduleSnapshot, error)
	AcceptPlan(context.Context, string, PlanSubmission) (PlanAccepted, error)
	Claim(context.Context, ClaimRequest) (ClaimResponse, error)
	SyncLauncher(context.Context, LauncherSyncRequest) (LauncherSyncResponse, error)
	Exchange(context.Context) (ExchangeResponse, error)
	Renew(context.Context, string, RenewalRequest) (RenewalResponse, error)
	TransitionJob(context.Context, string, string, JobTransitionRequest) (Applied, error)
	RecordStep(context.Context, string, string, StepReportRequest) error
	ReconcileJob(context.Context, string, string, ReconcileRequest) (ReconcileResponse, error)
	AcceptExpansion(context.Context, string, string, ExpansionSubmission) (ExpansionAccepted, error)
	Finish(context.Context, string, FinishRequest) (Applied, error)
	Cancel(context.Context, string, CancelRequest) (Applied, error)
	CancelJob(context.Context, string, string, CancelRequest) (Applied, error)
	ReadFailure(context.Context, string, string, int64) (*nodewire.JobFailure, error)
	Retry(context.Context, string, RetryRequest) (CreateRunResponse, error)
}
