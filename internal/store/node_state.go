package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// Logical node states use the terminal outcome as the terminal state name.
const (
	nodePending runstate.NodeState = "pending"
)

// Causes distinguish retry, materialization and cancellation even when their logical states coincide.
const (
	causeDependency       runstate.TransitionCause = "dependency"
	causeOwnerPolicy      runstate.TransitionCause = "owner_policy"
	causeAdmissionRefused runstate.TransitionCause = "admission_refused"

	causeApprovalResolve runstate.TransitionCause = "approval_resolve"
	causeApprovalTimeout runstate.TransitionCause = "approval_timeout"

	causeMaterialize runstate.TransitionCause = "materialize"

	causeCancel runstate.TransitionCause = "cancel"
)

// edgeGuard names predicates that the transition re-checks after locking the row.
type edgeGuard string

// Guard values are requirements, not actor-supplied booleans.
const (
	guardLauncherAward   edgeGuard = "exact_live_launcher_award"
	guardOwner           edgeGuard = "live_owner"
	guardOwnerPolicy     edgeGuard = "typed_owner_policy"
	guardUnpriced        edgeGuard = "authorized_unpriced_claim"
	guardDurationLimit   edgeGuard = "authorized_expired_cloud_claim"
	guardUnclaimed       edgeGuard = "unclaimed"
	guardDependency      edgeGuard = "store_dependency_verdict"
	guardHolder          edgeGuard = "live_exact_holder"
	guardAward           edgeGuard = "atomic_award"
	guardApproval        edgeGuard = "approval_resolution"
	guardApprovalTimeout edgeGuard = "approval_deadline_or_owner_deadline"
	guardQueueDeadline   edgeGuard = "queue_or_owner_deadline"
	guardMaterialize     edgeGuard = "unclaimed_or_self_claimed_and_readable_source"
	guardRetry           edgeGuard = "retryable_failure_with_budget"
	guardExpired         edgeGuard = "expired_claim"
	guardDisruptions     edgeGuard = "incremented_disruptions_below_cap"
	guardCancel          edgeGuard = "cancel_authority"
	guardOwnUnstarted    edgeGuard = "cancel_requested_unstarted_self_claim"
	guardCancelLapse     edgeGuard = "expired_claim_and_cancel_requested"
	guardDisruptionCap   edgeGuard = "expired_claim_increment_reaches_cap"
	guardPublication     edgeGuard = "live_run_bound_publisher_and_publish_intake"
)

// nodeEdge is a complete legal edge family; absence from the table means refusal.
type nodeEdge struct {
	From        []runstate.NodeState
	To          []runstate.NodeState
	Actors      []runstate.ActorKind
	Cause       runstate.TransitionCause
	Guards      []edgeGuard
	RequestOnly bool
}

// nodeTransitions returns fresh data so callers cannot mutate the store's legal transition table.
// Insertions start at pending with state_seq=0 through AcceptPlan or AcceptExpansion and are not edges.
func nodeTransitions() []nodeEdge {
	terminal := []runstate.NodeState{runstate.NodeSuccess, runstate.NodeFailed, runstate.NodeCancelled, runstate.NodeSkipped, runstate.NodeSuperseded, runstate.NodeMemoized}
	owners := []runstate.ActorKind{runstate.ActorController, runstate.ActorRunHost}
	cancellers := []runstate.ActorKind{runstate.ActorOperator, runstate.ActorController, runstate.ActorReaper}
	return []nodeEdge{
		{[]runstate.NodeState{runstate.NodeClaimed, runstate.NodeRunning}, []runstate.NodeState{runstate.NodeFailed}, []runstate.ActorKind{runstate.ActorLauncher}, runstate.CauseLaunchRejected, []edgeGuard{guardLauncherAward}, false},
		{[]runstate.NodeState{nodePending, runstate.NodeReady}, []runstate.NodeState{runstate.NodeFailed}, []runstate.ActorKind{runstate.ActorClaimant}, runstate.CauseUnpriced, []edgeGuard{guardUnclaimed, guardUnpriced}, false},
		{[]runstate.NodeState{nodePending, runstate.NodeReady}, []runstate.NodeState{runstate.NodeFailed}, []runstate.ActorKind{runstate.ActorClaimant}, runstate.CauseDurationLimit, []edgeGuard{guardUnclaimed, guardDurationLimit}, false},
		{[]runstate.NodeState{nodePending}, terminal, []runstate.ActorKind{runstate.ActorOperator}, runstate.CausePublish, []edgeGuard{guardPublication}, false},
		{[]runstate.NodeState{nodePending}, []runstate.NodeState{nodePending}, []runstate.ActorKind{runstate.ActorOperator}, runstate.CausePublishAttempt, []edgeGuard{guardPublication}, false},
		{[]runstate.NodeState{nodePending}, []runstate.NodeState{runstate.NodeReady}, owners, runstate.CauseRelease, []edgeGuard{guardOwner, guardUnclaimed}, false},
		{[]runstate.NodeState{nodePending}, []runstate.NodeState{runstate.NodeSkipped, runstate.NodeCancelled}, owners, causeDependency, []edgeGuard{guardOwner, guardUnclaimed, guardDependency}, false},
		{[]runstate.NodeState{nodePending}, []runstate.NodeState{runstate.NodeFailed, runstate.NodeSkipped}, owners, causeOwnerPolicy, []edgeGuard{guardOwner, guardUnclaimed, guardOwnerPolicy}, false},
		{[]runstate.NodeState{nodePending}, []runstate.NodeState{runstate.NodeFailed, runstate.NodeSkipped}, owners, causeAdmissionRefused, []edgeGuard{guardOwner, guardUnclaimed}, false},
		{[]runstate.NodeState{nodePending, runstate.NodeReady}, []runstate.NodeState{runstate.NodeApprovalPending}, owners, runstate.CauseApprovalOpen, []edgeGuard{guardOwner, guardUnclaimed}, false},
		{[]runstate.NodeState{runstate.NodeApprovalPending}, []runstate.NodeState{runstate.NodeSuccess, runstate.NodeFailed}, []runstate.ActorKind{runstate.ActorOperator}, causeApprovalResolve, []edgeGuard{guardApproval}, false},
		{[]runstate.NodeState{runstate.NodeApprovalPending}, []runstate.NodeState{runstate.NodeSuccess, runstate.NodeFailed}, []runstate.ActorKind{runstate.ActorReaper, runstate.ActorRunHost}, causeApprovalTimeout, []edgeGuard{guardApprovalTimeout}, false},
		{[]runstate.NodeState{runstate.NodeReady}, []runstate.NodeState{nodePending}, owners, runstate.CauseRevoke, []edgeGuard{guardOwner, guardUnclaimed}, false},
		{[]runstate.NodeState{runstate.NodeReady}, []runstate.NodeState{runstate.NodeClaimed}, []runstate.ActorKind{runstate.ActorHolder, runstate.ActorRunHost}, runstate.CauseAward, []edgeGuard{guardAward, guardUnclaimed}, false},
		{[]runstate.NodeState{nodePending, runstate.NodeReady}, []runstate.NodeState{runstate.NodeFailed}, []runstate.ActorKind{runstate.ActorReaper}, runstate.CauseQueueTimeout, []edgeGuard{guardQueueDeadline, guardUnclaimed}, false},
		{[]runstate.NodeState{nodePending, runstate.NodeReady, runstate.NodeClaimed}, terminal, owners, causeMaterialize, []edgeGuard{guardOwner, guardMaterialize}, false},
		{[]runstate.NodeState{runstate.NodeClaimed}, []runstate.NodeState{runstate.NodeRunning}, []runstate.ActorKind{runstate.ActorHolder}, runstate.CauseStart, []edgeGuard{guardHolder}, false},
		{[]runstate.NodeState{runstate.NodeClaimed}, []runstate.NodeState{nodePending}, []runstate.ActorKind{runstate.ActorHolder}, runstate.CauseRelease, []edgeGuard{guardHolder}, false},
		{[]runstate.NodeState{runstate.NodeClaimed}, []runstate.NodeState{nodePending}, []runstate.ActorKind{runstate.ActorReaper}, runstate.CauseLeaseLapse, []edgeGuard{guardExpired}, false},
		{[]runstate.NodeState{runstate.NodeClaimed}, terminal, []runstate.ActorKind{runstate.ActorHolder}, runstate.CauseReport, []edgeGuard{guardHolder}, false},
		{[]runstate.NodeState{runstate.NodeRunning}, []runstate.NodeState{runstate.NodeRunning}, []runstate.ActorKind{runstate.ActorHolder}, runstate.CauseRetry, []edgeGuard{guardHolder, guardRetry}, false},
		{[]runstate.NodeState{runstate.NodeRunning}, terminal, []runstate.ActorKind{runstate.ActorHolder}, runstate.CauseReport, []edgeGuard{guardHolder}, false},
		{[]runstate.NodeState{runstate.NodeRunning}, []runstate.NodeState{nodePending}, []runstate.ActorKind{runstate.ActorReaper}, runstate.CauseLeaseLapse, []edgeGuard{guardExpired, guardDisruptions}, false},
		{[]runstate.NodeState{runstate.NodeRunning}, []runstate.NodeState{runstate.NodeFailed}, []runstate.ActorKind{runstate.ActorReaper}, runstate.CauseLeaseLapse, []edgeGuard{guardDisruptionCap}, false},
		{[]runstate.NodeState{runstate.NodeClaimed, runstate.NodeRunning}, []runstate.NodeState{runstate.NodeCancelled}, []runstate.ActorKind{runstate.ActorReaper}, runstate.CauseLeaseLapse, []edgeGuard{guardCancelLapse}, false},
		{[]runstate.NodeState{nodePending, runstate.NodeReady, runstate.NodeApprovalPending}, []runstate.NodeState{runstate.NodeCancelled}, cancellers, causeCancel, []edgeGuard{guardCancel, guardUnclaimed}, false},
		{[]runstate.NodeState{runstate.NodeClaimed, runstate.NodeRunning}, []runstate.NodeState{runstate.NodeCancelled}, cancellers, causeCancel, []edgeGuard{guardCancel}, true},
		{[]runstate.NodeState{nodePending, runstate.NodeReady, runstate.NodeApprovalPending}, []runstate.NodeState{runstate.NodeCancelled}, []runstate.ActorKind{runstate.ActorRunHost}, causeCancel, []edgeGuard{guardOwner, guardCancel, guardUnclaimed}, false},
		{[]runstate.NodeState{runstate.NodeClaimed}, []runstate.NodeState{runstate.NodeCancelled}, []runstate.ActorKind{runstate.ActorRunHost}, causeCancel, []edgeGuard{guardOwner, guardCancel, guardOwnUnstarted}, false},
		{[]runstate.NodeState{runstate.NodeClaimed, runstate.NodeRunning}, []runstate.NodeState{runstate.NodeCancelled}, []runstate.ActorKind{runstate.ActorRunHost}, causeCancel, []edgeGuard{guardOwner, guardCancel}, true},
	}
}

// transitionExtra carries only the columns owned by a particular edge; mismatched fields are refused.
type transitionExtra struct {
	BodySkipped string
	Publication *runspec.PublishedAttempt
	OwnerPolicy *runstate.OwnerPolicyResult
	Result      *runstate.NodeResult
	Materialize *runstate.MaterializeSource
	Approval    *runstate.ApprovalResolution
	Claim       *runstate.ClaimAward
	Attempt     *runstate.NodeAttempt
	RetryAt     *time.Time
	ExitedAt    *time.Time `json:"-"`
	AdmittedAt  *time.Time `json:"-"`
}

// safety: event time comes from the store clock; ExitedAt and AdmittedAt only bound the time the attempt ran.
type nodeTransition struct {
	Ref           runspec.NodeRef
	To            runstate.NodeState
	Actor         runstate.Actor
	Cause         runstate.TransitionCause
	SourceAttempt *runspec.AttemptOrdinal
	Extra         transitionExtra
}

// IllegalTransitionReason maps stale authority to lock_held and invalid edges to illegal_transition.
type IllegalTransitionReason string

// Refusal reasons are shared by the Go error and C2's API error mapping.
const (
	ReasonHolderRights    IllegalTransitionReason = "holder_rights"
	ReasonIllegalEdge     IllegalTransitionReason = "illegal_edge"
	ReasonStaleGeneration IllegalTransitionReason = "stale_generation"
	ReasonTerminal        IllegalTransitionReason = "terminal"
)

// ErrIllegalTransition refuses a failed write loudly; a zero-row mutation is never success.
type ErrIllegalTransition struct {
	From   string
	To     string
	Actor  runstate.ActorKind
	Reason IllegalTransitionReason
}

// Error supplies a stable reason without exposing a capability or result payload.
func (e *ErrIllegalTransition) Error() string {
	reason := strings.ReplaceAll(string(e.Reason), "_", " ")
	if e.From == "" && e.To == "" {
		return "illegal transition: " + reason
	}
	return fmt.Sprintf("illegal transition %s -> %s by %s: %s", e.From, e.To, e.Actor, reason)
}

// TransitionNode changes state, attempts, events, expansion barriers, holder release and settlement atomically.
func (t *Tenant) TransitionNode(ctx context.Context, command NodeCommand) (runstate.Applied, error) {
	if nilNodeCommand(command) {
		return runstate.Applied{}, authorityError(apierr.BadRequest, "node command is required")
	}
	change := command.nodeChange()
	var out runstate.Applied
	err := t.s.inBlobTx(ctx, func(tx *storeTx) error {
		var err error

		out, err = transitionNodeTx(ctx, tx, t.team, change)
		return err
	})
	return out, err
}

// safety: an expired claim is still claimed or running until the reaper commits an edge; readers cannot release it.
func nodeState(row runstate.NodeRow) (runstate.NodeState, error) {
	switch row.Status {
	case runstate.StatusDone:
		if !slices.Contains([]runstate.NodeState{runstate.NodeSuccess, runstate.NodeFailed, runstate.NodeCancelled, runstate.NodeSkipped, runstate.NodeSuperseded, runstate.NodeMemoized}, row.Outcome) || row.ClaimedBy != "" || row.LeaseExpiresAt != nil || row.CapabilityPrefix != "" || row.OwnerCapabilityPrefix != "" || row.FinishedAt == nil {
			return "", authorityError(hosterr.IntegrityFailure, "invalid terminal job state")
		}
		return row.Outcome, nil
	case runstate.StatusRunning:
		if row.ClaimedBy == "" || row.LeaseExpiresAt == nil || row.CapabilityPrefix == "" || row.Generation <= 0 || row.Attempt <= 0 {
			return "", authorityError(hosterr.IntegrityFailure, "running job has no claim or attempt")
		}
		return runstate.NodeRunning, nil
	case runstate.StatusApprovalPending:
		if row.ClaimedBy != "" || row.Outcome != "" {
			return "", authorityError(hosterr.IntegrityFailure, "invalid approval state")
		}
		return runstate.NodeApprovalPending, nil
	case runstate.StatusPending:
		if row.Outcome != "" || row.FinishedAt != nil {
			return "", authorityError(hosterr.IntegrityFailure, "invalid pending job")
		}
		if row.ClaimedBy != "" {
			if row.LeaseExpiresAt == nil || row.CapabilityPrefix == "" || row.Generation <= 0 {
				return "", authorityError(hosterr.IntegrityFailure, "incomplete job claim")
			}
			return runstate.NodeClaimed, nil
		}
		if row.LeaseExpiresAt != nil || row.CapabilityPrefix != "" || row.OwnerCapabilityPrefix != "" {
			return "", authorityError(hosterr.IntegrityFailure, "orphan job claim fields")
		}
		if row.ReadyAt != nil {
			return runstate.NodeReady, nil
		}
		return nodePending, nil
	default:
		return "", authorityError(hosterr.IntegrityFailure, "unknown job status")
	}
}

// safety: holder rights and replay digest are rechecked under locks using the store clock before any status write.
func transitionNodeStateTx(ctx context.Context, tx *storeTx, team Team, change nodeTransition) (runstate.Applied, error) {
	return transitionNodeStateWithRowTx(ctx, tx, team, change, nil)
}

func transitionNodeStateWithRowTx(ctx context.Context, tx *storeTx, team Team, change nodeTransition, appliedRow *runstate.NodeRow) (runstate.Applied, error) {
	tx.noteRunChange(team, string(change.Ref.RunID))
	if err := validateSourceAttempt(change); err != nil {
		return runstate.Applied{}, err
	}
	if err := prepareStateActorTx(ctx, tx, team, string(change.Ref.RunID), change.Actor); err != nil {
		return runstate.Applied{}, err
	}
	if change.Cause == causeMaterialize {
		var err error
		change, err = materializeChangeTx(ctx, tx, team, change)
		if err != nil {
			return runstate.Applied{}, err
		}
	}
	if err := lockStateRunTx(ctx, tx, team, string(change.Ref.RunID)); err != nil {
		return runstate.Applied{}, err
	}
	var now time.Time
	var row runstate.NodeRow
	var err error
	if (change.Actor.Kind == runstate.ActorController || change.Cause == runstate.CauseReport || change.Cause == runstate.CauseStart) && tx.store.usesPostgresClock() {
		row, err = scanNodeRef(tx.store, team, change.Ref, tx.queryRowWithClock(ctx, &now, readNodeSQL, team, change.Ref.RunID, change.Ref.NodeID))
	} else {
		now = tx.now(ctx)
		row, err = readNodeTx(ctx, tx, team, change.Ref)
	}
	if err != nil {
		return runstate.Applied{}, err
	}
	from, err := nodeState(row)
	if err != nil {
		return runstate.Applied{}, err
	}
	if change.Cause == causeApprovalTimeout && change.To == "" {
		var policy string
		if err := tx.QueryRowContext(ctx, `SELECT on_timeout FROM approvals WHERE team=? AND run_id=? AND node_id=?`, team, row.Ref.RunID, row.Ref.NodeID).Scan(&policy); err != nil {
			return runstate.Applied{}, err
		}
		change.To = approvalTimeoutOutcome(policy)
	}
	digest, err := stateHash(change)
	if err != nil {
		return runstate.Applied{}, err
	}
	if change.Actor.Kind == runstate.ActorReaper {
		if err := checkReaperTx(change.Actor); err != nil {
			return runstate.Applied{}, err
		}
	}
	if row.StateDigest == digest && reflect.DeepEqual(row.StateActor, change.Actor) {
		if change.Actor.Kind == runstate.ActorRunHost {
			if err := checkOwnerTx(ctx, tx, team, change.Actor, string(change.Ref.RunID)); err != nil {
				return runstate.Applied{}, err
			}
		}
		return runstate.Applied{Replayed: true, CancelRequested: row.CancelRequestedAt != nil && row.Status != runstate.StatusDone, StateSeq: row.StateSeq, Generation: row.Generation, Attempt: row.Attempt}, nil
	}
	if err := validateResultProofTx(ctx, tx, team, change.Actor, change.Ref, int64(row.Attempt)); err != nil {
		return runstate.Applied{}, err
	}
	if change.SourceAttempt != nil && *change.SourceAttempt != row.Attempt {
		return runstate.Applied{}, holderRefusal()
	}
	refusal := func(reason IllegalTransitionReason) (runstate.Applied, error) {
		return runstate.Applied{}, &ErrIllegalTransition{From: string(from), To: string(change.To), Actor: change.Actor.Kind, Reason: reason}
	}
	if row.Status == runstate.StatusDone {
		return refusal(ReasonTerminal)
	}
	var edge *nodeEdge
	for _, candidate := range nodeTransitions() {
		if candidate.Cause == change.Cause && slices.Contains(candidate.From, from) && slices.Contains(candidate.To, change.To) && slices.Contains(candidate.Actors, change.Actor.Kind) {
			// safety: a run host's cancel finalizes a claim only when the claim is its own unstarted self-claim
			// whose cancellation was requested; any other claim takes the next edge and stays a request.
			if slices.Contains(candidate.Guards, guardOwnUnstarted) {
				own, err := ownUnstartedCancellationTx(ctx, tx, team, row, change.Actor)
				if err != nil {
					return runstate.Applied{}, err
				}
				if !own {
					continue
				}
			}
			e := candidate
			edge = &e
			break
		}
	}
	if edge == nil {
		return refusal(ReasonIllegalEdge)
	}
	loadSpec := claimSpecLoader(ctx, tx, team, string(change.Ref.RunID))
	if err := guardNodeEdgeTx(ctx, tx, team, row, change, *edge, now, loadSpec); err != nil {
		return runstate.Applied{}, err
	}
	if change.Cause == runstate.CauseStart || change.Cause == runstate.CauseRetry {
		if err := checkStartPermitTx(ctx, tx, team, row); err != nil {
			return runstate.Applied{}, err
		}
	}
	releasedEvaluation := false
	if change.To == runstate.NodeApprovalPending || change.Extra.OwnerPolicy != nil && (change.Extra.OwnerPolicy.Kind == runstate.PolicyApprovalBypass || change.Extra.OwnerPolicy.Kind == runstate.PolicyApprovalFail) {
		releasedEvaluation, err = evaluationReleasedTx(ctx, tx, team, change.Ref, "job_approval_ready", row.Generation)
		if err != nil {
			return runstate.Applied{}, err
		}
	}
	if (change.To == runstate.NodeReady || change.To == runstate.NodeApprovalPending) && !releasedEvaluation {
		admitted, err := admitReleaseTx(ctx, tx, team, string(change.Ref.RunID), change.Actor, loadSpec)
		if err != nil {
			return runstate.Applied{}, err
		}
		if !admitted {
			return runstate.Applied{Waiting: true}, nil
		}
	}
	if err := attachNodeResultRecordsTx(ctx, tx, team, row, change); err != nil {
		return runstate.Applied{}, err
	}
	previous := row
	if err := applyNodeEdgeTx(ctx, tx, team, &row, change, *edge, now); err != nil {
		return runstate.Applied{}, err
	}
	row.StateSeq++
	row.StateDigest = digest
	row.StateActor = change.Actor
	if err := writeNodeStateTx(ctx, tx, team, row); err != nil {
		return runstate.Applied{}, err
	}
	if !edge.RequestOnly {
		if err := writeNodeResultTx(ctx, tx, team, row, change); err != nil {
			return runstate.Applied{}, err
		}
	}
	kind := ""
	for _, event := range nodeEvents() {
		if event.To == change.To && event.RequestOnly == edge.RequestOnly && (event.Cause == "" || event.Cause == change.Cause) {
			kind = event.Kind
			break
		}
	}
	if kind == "" {
		return runstate.Applied{}, errors.New("job transition has no event")
	}
	var payload any = change.Extra.Result
	if change.Extra.BodySkipped != "" {
		payload = struct {
			BodySkipped string `json:"body_skipped"`
			*runstate.NodeResult
		}{change.Extra.BodySkipped, change.Extra.Result}
	}
	if change.Cause == runstate.CauseRetry {
		payload = struct {
			Attempt runspec.AttemptOrdinal `json:"attempt"`
			*runstate.NodeResult
		}{row.Attempt, change.Extra.Result}
	}
	if change.Cause == runstate.CauseLeaseLapse || change.Cause == runstate.CauseRelease && change.To == nodePending {
		payload, err = claimEndTx(ctx, tx, team, change)
		if err != nil {
			return runstate.Applied{}, err
		}
	}
	if err := appendStateEventTx(ctx, tx, team, change.Ref, kind, row.StateSeq, payload, now); err != nil {
		return runstate.Applied{}, err
	}
	if change.Cause == causeApprovalResolve || change.Cause == causeApprovalTimeout || change.Cause == causeCancel {
		actor, err := stateAuditActorTx(ctx, tx, team, change.Actor)
		if err != nil {
			return runstate.Applied{}, err
		}
		node := digestAudit(string(row.Ref.NodeID))
		var payload auditPayload = auditCancellation{RunID: string(row.Ref.RunID), Node: &node}
		if change.Cause != causeCancel {
			decision := auditRequestDecision("timed_out")
			if change.Cause == causeApprovalResolve {
				decision = auditRequestDecision(change.Extra.Approval.Decision)
			}
			payload = auditApprovalDecision{RunID: string(row.Ref.RunID), Node: node, Decision: decision}
		}
		if err := tx.operator.recordAudit(ctx, tx, auditContext{At: now, Team: team, Actor: actor}, payload); err != nil {
			return runstate.Applied{}, err
		}
	}
	if err := transitionNodeBillingTx(ctx, tx, team, previous, change, *edge, now); err != nil {
		return runstate.Applied{}, err
	}
	if row.CancelRequestedAt != nil {
		if err := clampRunLeasesTx(ctx, tx, team, string(change.Ref.RunID), string(change.Ref.NodeID)); err != nil {
			return runstate.Applied{}, err
		}
	}
	if change.Actor.Kind == runstate.ActorRunHost && change.Actor.Owner.Kind == runstate.OwnerEval {
		if err := finishApprovalEvaluationTx(ctx, tx, team, previous, change); err != nil {
			return runstate.Applied{}, err
		}
	}
	if appliedRow != nil {
		*appliedRow = row
	}
	return runstate.Applied{CancelRequested: edge.RequestOnly, StateSeq: row.StateSeq, Generation: row.Generation, Attempt: row.Attempt}, nil
}

func validateSourceAttempt(change nodeTransition) error {
	required := change.Actor.Kind == runstate.ActorHolder && slices.Contains([]runstate.TransitionCause{runstate.CauseStart, runstate.CauseRetry, runstate.CauseReport, runstate.CauseRelease}, change.Cause)
	if required {
		if change.SourceAttempt == nil || *change.SourceAttempt < 0 {
			return authorityError(apierr.BadRequest, "holder transition requires a nonnegative source attempt")
		}
	} else if change.SourceAttempt != nil {
		return authorityError(apierr.BadRequest, "source attempt is only valid for holder execution transitions")
	}
	return nil
}

func validateRecordedFailure(ref runspec.NodeRef, failure *nodewire.JobFailure) error {
	if runspec.NodeID(failure.Job) != ref.NodeID || failure.Stage == "" || failure.Error == nil {
		return authorityError(apierr.BadRequest, "failure requires its job, stage and structured error")
	}
	if int64(len(failure.Error.Message)) > limits.ErrorBytes {
		return authorityError(apierr.BadRequest, fmt.Sprintf("job %q failure error is %d bytes; the limit is %d", ref.NodeID, len(failure.Error.Message), limits.ErrorBytes))
	}
	raw, err := json.Marshal(failure.Error)
	if err != nil {
		return err
	}
	_, err = apierr.DecodeInner(raw)
	return err
}

// safety: plan and expansion insertion share state_seq=0 and reject a conflicting spec hash. Row validity, the
// node limit and placement are judged for every job in plan order before anything is written, so the first job
// they refuse and its refusal match inserting the jobs one at a time; encoding and SQL errors surface after them.
func insertNodesTx(ctx context.Context, tx *storeTx, team Team, runID string, rows []runstate.NodeRow, jobSeals [][]byte) error {
	if len(rows) == 0 {
		return nil
	}
	limit, err := readNodesPerRunTx(ctx, tx, team, runID)
	if err != nil {
		return err
	}
	run, err := readClaimContextRunTx(ctx, tx, team, runID)
	if err != nil {
		return err
	}
	type claimKeys struct{ requirements, context string }
	claims := make([]claimKeys, len(rows))
	requirements := map[string][]string{}
	contexts := map[claimKeys]bool{}
	var requirementOrder []string
	var contextOrder []claimKeys
	for i, row := range rows {
		if row.Ref.RunID != runspec.RunID(runID) || row.Ref.NodeID == "" || row.Status != runstate.StatusPending || row.StateSeq != 0 || row.ClaimedBy != "" || row.Generation != 0 || row.SpecHash == "" {
			return errors.New("invalid initial job")
		}
		if err := limit.admit(i); err != nil {
			return err
		}
		execution, err := json.Marshal(row.Execution)
		if err != nil {
			return err
		}
		if err := checkJobPlacement(run.placement, row); err != nil {
			return err
		}
		requirement, terms, err := claimRequirements(row.Execution.Requires.Value)
		if err != nil {
			return err
		}
		if _, seen := requirements[requirement]; requirement != "" && !seen {
			requirements[requirement] = terms
			requirementOrder = append(requirementOrder, requirement)
		}
		claimContext, err := run.id(string(row.Ref.NodeID), capability.UnitNode, requirement, execution)
		if err != nil {
			return err
		}
		claims[i] = claimKeys{requirement, claimContext}
		if !contexts[claims[i]] {
			contexts[claims[i]] = true
			contextOrder = append(contextOrder, claims[i])
		}
	}
	for _, id := range requirementOrder {
		if err := persistClaimRequirementTermsTx(ctx, tx, team, id, requirements[id]); err != nil {
			return err
		}
	}
	for _, key := range contextOrder {
		if err := run.persistTx(ctx, tx, team, key.context, key.requirements, capability.UnitNode); err != nil {
			return err
		}
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),-1)+1 FROM nodes WHERE team=? AND run_id=?`, team, runID).Scan(&seq); err != nil {
		return err
	}
	tx.noteRunChange(team, runID)
	args := make([]any, 0, insertNodeBatch*insertNodeColumns)
	for start := 0; start < len(rows); {
		// perf: batches of powers of two keep the statement texts few enough for the prepared-statement cache,
		// and encoding each batch just before its write keeps memory bounded by the batch, not the plan.
		size := insertNodeBatch
		for size > len(rows)-start {
			size /= 2
		}
		args = args[:0]
		for i := start; i < start+size; i++ {
			row := rows[i]
			execution, err := json.Marshal(row.Execution)
			if err != nil {
				return err
			}
			storedSpec, err := encodeNodeSpec(tx.store.runEnvCipher, team, runID, string(row.Ref.NodeID), row.Spec)
			if err != nil {
				return err
			}
			var seal []byte
			if jobSeals != nil {
				seal = jobSeals[i]
			}
			args = append(args, team, runID, row.Ref.NodeID, storedSpec, row.SpecHash, execution, row.Expansion, claims[i].requirements, claims[i].context, seq+int64(i), seal)
		}
		if _, err := tx.execContext(ctx, `INSERT INTO nodes(team,run_id,node_id,spec_json,spec_hash,execution_json,expansion,claim_requirements,claim_context,seq,compact_exchange_seal,status) VALUES `+insertNodeRow+strings.Repeat(`,`+insertNodeRow, size-1), args...); err != nil {
			return err
		}
		clear(args)
		start += size
	}
	return nil
}

const (
	insertNodeColumns = 11
	insertNodeRow     = `(?,?,?,?,?,?,?,?,?,?,?,'pending')`
	// safety: 128 rows of eleven parameters stay far below both dialects' parameter limits.
	insertNodeBatch = 128
)

func stateHash(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func guardNodeEdgeTx(ctx context.Context, tx *storeTx, team Team, row runstate.NodeRow, change nodeTransition, edge nodeEdge, now time.Time, loadSpec func() (*claimSpec, error)) error {
	if reason := change.Extra.BodySkipped; reason != "" && (change.Cause != runstate.CauseReport || reason != "memo" || change.To != runstate.NodeMemoized) {
		return authorityError(apierr.BadRequest, "body skip evidence conflicts with report")
	}
	if change.Extra.Result != nil {
		if change.Extra.Result.Failure != nil && change.Extra.Result.Outcome != runstate.NodeFailed {
			return authorityError(apierr.BadRequest, "recorded failure requires a failed outcome")
		}
		if !slices.Contains([]runstate.NodeState{runstate.NodeSuccess, runstate.NodeFailed, runstate.NodeCancelled, runstate.NodeSkipped, runstate.NodeSuperseded, runstate.NodeMemoized}, change.Extra.Result.Outcome) {
			return errors.New("result requires terminal outcome")
		}
		if change.Extra.Result.Outcome != change.To && change.Cause != runstate.CauseRetry {
			return errors.New("result does not match transition")
		}
		if int64(len(change.Extra.Result.MaskedError)) > limits.ErrorBytes {
			return fmt.Errorf("job %q error is %d bytes; the limit is %d", change.Ref.NodeID, len(change.Extra.Result.MaskedError), limits.ErrorBytes)
		}
	}
	if change.Extra.Materialize != nil && change.Cause != causeMaterialize {
		return errors.New("unexpected materialization")
	}
	if change.Extra.OwnerPolicy != nil && change.Cause != causeOwnerPolicy {
		return errors.New("unexpected owner policy result")
	}
	if change.Extra.Approval != nil && change.Cause != causeApprovalResolve && change.Cause != causeApprovalTimeout {
		return errors.New("unexpected approval")
	}
	if change.Extra.Claim != nil && change.Cause != runstate.CauseAward {
		return errors.New("unexpected claim")
	}
	if change.Extra.Attempt != nil && change.Cause != runstate.CauseStart {
		return errors.New("unexpected attempt")
	}
	if change.Extra.RetryAt != nil && change.Cause != runstate.CauseRetry {
		return errors.New("unexpected retry time")
	}
	if change.Extra.Publication != nil && change.Cause != runstate.CausePublishAttempt {
		return errors.New("unexpected publication attempt")
	}
	for _, guard := range edge.Guards {
		switch guard {
		case guardOwner:
			if change.Actor.Owner.Kind == runstate.OwnerEval {
				if err := checkApprovalEvaluationTx(ctx, tx, team, row, change); err != nil {
					return err
				}
				continue
			}
			check := checkOwnerTx
			if change.Cause == causeCancel {
				check = checkOwnerLeaseTx
			}
			if err := check(ctx, tx, team, change.Actor, string(row.Ref.RunID)); err != nil {
				return err
			}
			if change.To == runstate.NodeReady {
				spec, err := loadSpec()
				if err != nil {
					return err
				}
				if spec != nil && guardRefusal(spec.Resolved.Guards) != "" {
					return errors.New("guard refused job release")
				}
			}
		case guardLauncherAward:
			award, err := checkLauncherActorTx(ctx, tx, team, string(row.Ref.RunID), change.Actor)
			if err != nil {
				return err
			}
			if award.Claim.Kind != capability.UnitNode || runspec.NodeID(award.Claim.NodeID) != row.Ref.NodeID {
				return holderRefusal()
			}
		case guardDependency:
			snapshot, err := readSchedulingSnapshotTx(ctx, tx, team, string(row.Ref.RunID))
			if err != nil {
				return err
			}
			graph, err := snapshot.Scheduling()
			if err != nil {
				return err
			}
			matched := false
			for _, decision := range Decide(graph).Nodes {
				if decision.NodeID == string(row.Ref.NodeID) && decision.Kind == DecisionTerminal && runstate.NodeState(decision.Outcome) == change.To {
					matched = true
					break
				}
			}
			if !matched {
				return errors.New("dependency verdict differs from the accepted graph")
			}
		case guardUnclaimed:
			if row.ClaimedBy != "" {
				return holderRefusal()
			}
		case guardUnpriced:
			if err := checkUnpricedClaimTx(ctx, tx, row, change); err != nil {
				return err
			}
		case guardDurationLimit:
			if err := checkExpiredClaimTx(ctx, tx, team, row, change, now); err != nil {
				return err
			}
		case guardOwnerPolicy:
			run, err := readRunTx(ctx, tx, team, string(row.Ref.RunID))
			if err != nil {
				return err
			}
			if run.CancelRequestedAt != nil || row.CancelRequestedAt != nil {
				return holderRefusal()
			}
			if err := checkNodeOwnerPolicy(row, change); err != nil {
				return err
			}
		case guardHolder:
			if err := checkHolderTx(ctx, tx, team, row, change.Actor); err != nil {
				return err
			}
		case guardCancel:
			if err := checkCancelActorTx(ctx, tx, team, change.Actor, string(row.Ref.RunID)); err != nil {
				return err
			}
		case guardOwnUnstarted:
			// safety: ownUnstartedCancellationTx selected this edge under the same run lock and row read.
		case guardExpired, guardDisruptions, guardCancelLapse, guardDisruptionCap:
			if row.LeaseExpiresAt == nil || row.LeaseExpiresAt.After(now) {
				return holderRefusal()
			}
			cancel := row.CancelRequestedAt != nil
			run, err := readRunTx(ctx, tx, team, string(row.Ref.RunID))
			if err != nil {
				return err
			}
			cancel = cancel || run.CancelRequestedAt != nil
			if (guard == guardCancelLapse) != cancel {
				return holderRefusal()
			}
			if guard == guardDisruptions && row.Disruptions+1 >= limits.MaxDisruptions {
				return errors.New("job disruption limit reached")
			}
			if guard == guardDisruptionCap && row.Disruptions+1 < limits.MaxDisruptions {
				return errors.New("job disruption limit not reached")
			}
		case guardRetry:
			if change.Extra.Result == nil || change.Extra.Result.Outcome != runstate.NodeFailed || row.ApplicationRetries >= row.Execution.Retry.Value || row.CancelRequestedAt != nil {
				return errors.New("job retry budget exhausted or invalid retry")
			}
		case guardAward:
			award := change.Extra.Claim
			if award == nil || award.Holder == "" || award.CapabilityPrefix == "" || award.Generation != row.Generation+1 || !award.LeaseExpiresAt.After(now) {
				return holderRefusal()
			}
			cap, err := loadCapabilityTx(ctx, tx, award.CapabilityPrefix)
			if err != nil {
				return err
			}
			awarded := runspec.NodeFence{RunID: row.Ref.RunID, NodeID: row.Ref.NodeID, Holder: award.Holder, Generation: award.Generation}
			if change.Actor.CapabilityPrefix != award.CapabilityPrefix || awarded != change.Actor.NodeFence {
				return holderRefusal()
			}
			if cap.Team != string(team) || awarded != (runspec.NodeFence{RunID: runspec.RunID(cap.Binding.RunID), NodeID: runspec.NodeID(cap.Binding.NodeID), Holder: cap.Binding.Holder, Generation: runspec.ClaimGeneration(cap.Binding.Generation)}) {
				return holderRefusal()
			}
		case guardQueueDeadline:
			if groupWaitExpired(row, now) {
				continue
			}
			run, err := readRunTx(ctx, tx, team, string(row.Ref.RunID))
			if err != nil {
				return err
			}
			wait := runClaimWait(run)
			if !wait.Set || wait.Value <= 0 || row.QueueStartedAt == nil || row.QueueStartedAt.Add(wait.Value).After(now) {
				return errors.New("queue deadline not reached")
			}
		case guardApproval, guardApprovalTimeout:
			return checkApprovalEdgeTx(ctx, tx, team, row, change, now)
		case guardMaterialize:
			if change.Extra.Materialize == nil || change.Extra.Result == nil {
				return errors.New("materialization requires transactional source read authority")
			}
		case guardPublication:
			if err := checkPublisherTx(ctx, tx, team, change.Actor, string(row.Ref.RunID)); err != nil {
				return err
			}
			if change.Cause == runstate.CausePublish && row.Attempt > 0 {
				var outcome runstate.NodeState
				if err := tx.QueryRowContext(ctx, `SELECT outcome FROM node_attempts WHERE team=? AND run_id=? AND node_id=? AND attempt=? AND generation=?`, team, row.Ref.RunID, row.Ref.NodeID, row.Attempt, row.Generation).Scan(&outcome); err != nil {
					return err
				}
				if outcome != change.To {
					return errors.New("publication result differs from its imported attempt")
				}
			}
		default:
			return errors.New("unsupported transition guard")
		}
	}
	return nil
}

func applyNodeEdgeTx(ctx context.Context, tx *storeTx, team Team, row *runstate.NodeRow, change nodeTransition, edge nodeEdge, now time.Time) error {
	tx.noteRunChange(team, string(row.Ref.RunID))
	if change.Cause == runstate.CausePublishAttempt {
		return importPublishedAttemptTx(ctx, tx, team, row, change)
	}
	if edge.RequestOnly {
		if row.CancelRequestedAt == nil {
			row.CancelRequestedAt = &now
			if change.Extra.Result != nil {
				row.CancelReason = change.Extra.Result.Reason
			}
		}
		return nil
	}
	finished := nodeFinishedAt(*row, change, now)
	row.StartedAt = nodeStartedAt(*row, change, finished)
	if row.Status == runstate.StatusRunning && (change.To != runstate.NodeRunning || change.Cause == runstate.CauseRetry) {
		outcome, reason := change.To, ""
		if change.Extra.Result != nil {
			outcome, reason = change.Extra.Result.Outcome, change.Extra.Result.Reason
		}
		if change.Cause == runstate.CauseLeaseLapse {
			outcome, reason = runstate.NodeFailed, failureAgentLost
			if change.To == runstate.NodeCancelled {
				outcome, reason = runstate.NodeCancelled, "cancelled"
			}
		}
		result, err := tx.execContext(ctx, `UPDATE node_attempts SET started_at=?,finished_at=?,outcome=?,failure_reason=? WHERE team=? AND run_id=? AND node_id=? AND attempt=? AND generation=? AND finished_at IS NULL`, timeNS(row.StartedAt), finished.UnixNano(), outcome, reason, team, row.Ref.RunID, row.Ref.NodeID, row.Attempt, row.Generation)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("attempt closure did not match live attempt")
		}
		// Reusable memos become independent of producer retention with committed success.
		memoSQL := `DELETE FROM blob_records WHERE team=? AND kind='memo' AND run_id=? AND source_node_id=? AND source_attempt=? AND source_generation=?`
		if outcome == runstate.NodeSuccess {
			memoSQL = `UPDATE blob_records SET run_id=NULL WHERE team=? AND kind='memo' AND run_id=? AND source_node_id=? AND source_attempt=? AND source_generation=?`
		}
		if _, err := tx.execContext(ctx, memoSQL, team, row.Ref.RunID, row.Ref.NodeID, row.Attempt, row.Generation); err != nil {
			return err
		}
		stepState := stepFailed
		switch outcome {
		case runstate.NodeSuccess:
			stepState = stepPassed
		case runstate.NodeCancelled:
			stepState = stepCancelled
		}
		if _, err := tx.execContext(ctx, `UPDATE node_steps SET status=?,finished_at=? WHERE team=? AND run_id=? AND node_id=? AND attempt=? AND generation=? AND status='running'`, stepState, now.UnixNano(), team, row.Ref.RunID, row.Ref.NodeID, row.Attempt, row.Generation); err != nil {
			return err
		}
	}
	switch change.To {
	case runstate.NodeReady:
		row.ReadyAt = &now
		if row.QueueStartedAt == nil {
			row.QueueStartedAt = &now
		}
	case runstate.NodeClaimed:
		// safety: the only writer of trusted_host. Each claim records its own holder's host, so a holder that
		// finishes without starting never inherits the last attempt's.
		trusted, err := claimHostTrustedTx(ctx, tx, change.Actor.Authority)
		if err != nil {
			return err
		}
		if _, err := tx.execContext(ctx, `UPDATE nodes SET trusted_host=?,last_heartbeat=? WHERE team=? AND run_id=? AND node_id=?`, boolInt(trusted), now.UnixNano(), team, row.Ref.RunID, row.Ref.NodeID); err != nil {
			return err
		}
		award := change.Extra.Claim
		row.ClaimedBy = award.Holder
		row.CapabilityPrefix = award.CapabilityPrefix
		row.Generation = award.Generation
		row.LeaseExpiresAt = &award.LeaseExpiresAt
	case runstate.NodeRunning:
		if _, err := tx.execContext(ctx, "UPDATE nodes SET summary='',annotations_json=NULL WHERE team=? AND run_id=? AND node_id=?", team, row.Ref.RunID, row.Ref.NodeID); err != nil {
			return err
		}
		row.Status = runstate.StatusRunning
		row.QueueStartedAt = nil
		row.GroupWaitStartedAt = nil
		row.Attempt++
		row.StartedAt = &now
		if a := change.Extra.Attempt; a != nil {
			if a.Identity.Team != string(team) || runspec.RunID(a.Identity.RunID) != row.Ref.RunID || runspec.NodeID(a.Identity.NodeID) != row.Ref.NodeID || runspec.AttemptOrdinal(a.Identity.Attempt) != row.Attempt || runspec.ClaimGeneration(a.Identity.Generation) != row.Generation {
				return errors.New("attempt identity does not match claim")
			}
		}
		kind, name, location, err := attemptExecutorTx(ctx, tx, change.Actor, change.Extra.Attempt)
		if err != nil {
			return err
		}
		_, err = tx.execContext(ctx, `INSERT INTO node_attempts(team,run_id,node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`, team, row.Ref.RunID, row.Ref.NodeID, row.Attempt, row.Generation, row.ClaimedBy, row.CapabilityPrefix, kind, name, location, now.UnixNano())
		if err != nil {
			return err
		}
		if err := createLogStreamTx(ctx, tx, blob.LogSubject{Kind: blob.LogJobAttempt, Team: string(team), RunID: string(row.Ref.RunID), Attempt: &runspec.AttemptIdentity{Team: string(team), RunID: string(row.Ref.RunID), NodeID: string(row.Ref.NodeID), Generation: int64(row.Generation), Attempt: int64(row.Attempt)}}); err != nil {
			return err
		}
	case runstate.NodeApprovalPending:
		var job nodewire.JobSpec
		if err := json.Unmarshal(row.Spec, &job); err != nil {
			return err
		}
		if job.Approval == nil {
			return errors.New("job has no approval declaration")
		}
		timeout := row.Execution.ApprovalWait.Value.Milliseconds()
		policy := job.Approval.OnTimeout
		if policy == "" {
			policy = "fail"
		}
		if _, err := tx.execContext(ctx, `INSERT INTO approvals(team,run_id,node_id,requested_at,message,timeout_ms,on_timeout) VALUES (?,?,?,?,?,?,?)`, team, row.Ref.RunID, row.Ref.NodeID, now.UnixNano(), job.Approval.Message, timeout, policy); err != nil {
			return err
		}
		row.Status = runstate.StatusApprovalPending
	case nodePending:
		if change.Cause == runstate.CauseRelease {
			if err := releaseCapacityTx(ctx, tx, team, string(row.Ref.RunID), string(row.Ref.NodeID)); err != nil {
				return err
			}
		}
		if row.Status == runstate.StatusRunning && change.Cause == runstate.CauseLeaseLapse {
			row.Disruptions++
		}
		row.Status = runstate.StatusPending
		row.StartedAt = nil
		clearNodeClaim(row)
	default:
		if change.Cause == runstate.CauseLeaseLapse && row.Status == runstate.StatusRunning && change.To == runstate.NodeFailed {
			row.Disruptions++
		}
		row.Status = runstate.StatusDone
		row.Outcome = change.To
		row.FinishedAt = &finished
		row.QueueStartedAt = nil
		row.GroupWaitStartedAt = nil
		clearNodeClaim(row)
		if row.Expansion == runstate.ExpansionExpected && change.To != runstate.NodeSuccess && change.To != runstate.NodeMemoized {
			row.Expansion = runstate.ExpansionNone
		}
		if err := releaseCapacityTx(ctx, tx, team, string(row.Ref.RunID), string(row.Ref.NodeID)); err != nil {
			return err
		}
	}
	return nil
}

type claimEnd struct {
	Cause       runstate.TransitionCause `json:"cause"`
	LastHeardAt *time.Time               `json:"last_heard_at,omitempty"`
}

// safety: a lapse is noticed long after its runner went quiet, so the record says when it was last heard.
func claimEndTx(ctx context.Context, tx *storeTx, team Team, change nodeTransition) (claimEnd, error) {
	end := claimEnd{Cause: change.Cause}
	if change.Cause != runstate.CauseLeaseLapse {
		return end, nil
	}
	var heard sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT last_heartbeat FROM nodes WHERE team=? AND run_id=? AND node_id=?`, team, change.Ref.RunID, change.Ref.NodeID).Scan(&heard)
	if heard.Valid {
		end.LastHeardAt = new(time.Unix(0, heard.Int64).UTC())
	}
	return end, err
}

func nodeFinishedAt(row runstate.NodeRow, change nodeTransition, now time.Time) time.Time {
	if change.Cause != runstate.CauseReport && change.Cause != runstate.CauseRetry || change.Extra.ExitedAt == nil || change.Extra.ExitedAt.IsZero() {
		return now
	}
	finished := change.Extra.ExitedAt.UTC()
	// safety: observations clamp to receipt and, when clocks permit, the attempt start.
	if row.StartedAt != nil && finished.Before(*row.StartedAt) {
		finished = *row.StartedAt
	}
	if finished.After(now) {
		finished = now
	}
	return finished
}

// safety: an early check starts the attempt before its machine grant; that wait must not count as time the job ran.
func nodeStartedAt(row runstate.NodeRow, change nodeTransition, finished time.Time) *time.Time {
	admitted := change.Extra.AdmittedAt
	if row.StartedAt == nil || admitted == nil || admitted.Before(*row.StartedAt) || admitted.After(finished) {
		return row.StartedAt
	}
	return admitted
}

func clearNodeClaim(row *runstate.NodeRow) {
	row.ClaimedBy = ""
	row.CapabilityPrefix = ""
	row.OwnerCapabilityPrefix = ""
	row.LeaseExpiresAt = nil
	row.ReadyAt = nil
}

// safety: run locks serialize this full-row write with private queue-clock updates, leaving state_seq for edges.
// Generation and queue fences reject stale observations; a retained earlier start only shortens a pending wait.
func writeNodeStateTx(ctx context.Context, tx *storeTx, team Team, row runstate.NodeRow) error {
	actor, err := json.Marshal(row.StateActor)
	if err != nil {
		return err
	}
	var holder any
	if row.ClaimedBy != "" {
		holder = row.ClaimedBy
	}
	tx.noteRunChange(team, string(row.Ref.RunID))
	result, err := tx.execContext(ctx, `UPDATE nodes SET status=?,outcome=?,claimed_by=?,capability_prefix=?,owner_capability_prefix=?,generation=?,attempt=?,disruptions=?,ready_at=?,queue_started_at=?,group_wait_started_at=?,lease_expires_at=?,started_at=?,finished_at=?,cancel_requested_at=?,cancel_reason=?,state_seq=?,state_digest=?,state_actor=?,expansion=? WHERE team=? AND run_id=? AND node_id=? AND state_seq=?`, row.Status, row.Outcome, holder, row.CapabilityPrefix, row.OwnerCapabilityPrefix, row.Generation, row.Attempt, row.Disruptions, timeNS(row.ReadyAt), timeNS(row.QueueStartedAt), timeNS(row.GroupWaitStartedAt), timeNS(row.LeaseExpiresAt), timeNS(row.StartedAt), timeNS(row.FinishedAt), timeNS(row.CancelRequestedAt), row.CancelReason, row.StateSeq, row.StateDigest, actor, row.Expansion, team, row.Ref.RunID, row.Ref.NodeID, row.StateSeq-1)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("job state changed during transition")
	}
	if row.Status == runstate.StatusDone {
		return retireClaimContextTx(ctx, tx, team, UnitRef{Kind: capability.UnitNode, RunID: row.Ref.RunID, NodeID: row.Ref.NodeID})
	}
	return nil
}

func writeNodeResultTx(ctx context.Context, tx *storeTx, team Team, row runstate.NodeRow, change nodeTransition) error {
	result := change.Extra.Result
	if result == nil {
		clearFailure := row.Status == runstate.StatusDone || change.To == runstate.NodeRunning
		_, err := tx.execContext(ctx, `UPDATE nodes SET output_record=NULL,manifest_record=NULL,
            failure_json=CASE WHEN ? THEN NULL ELSE failure_json END
            WHERE team=? AND run_id=? AND node_id=?`, clearFailure, team, row.Ref.RunID, row.Ref.NodeID)
		return err
	}
	output, manifest, err := encodeNodeResultSelectors(row, result)
	if err != nil {
		return err
	}
	var failure []byte
	if result.Failure != nil {
		if err := validateRecordedFailure(row.Ref, result.Failure); err != nil {
			return err
		}
		failure, err = json.Marshal(result.Failure)
		if err != nil {
			return err
		}
	}
	_, err = tx.execContext(ctx, `UPDATE nodes SET output_record=?,manifest_record=?,error=?,failure_reason=?,exit_code=?,failure_json=?
        WHERE team=? AND run_id=? AND node_id=?`, output, manifest, result.MaskedError, result.Reason, result.ExitCode, failure, team, row.Ref.RunID, row.Ref.NodeID)
	return err
}

func timeNS(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UnixNano()
}

func appendStateEventTx(ctx context.Context, tx *storeTx, team Team, ref runspec.NodeRef, kind string, stateSeq int64, payload any, now time.Time) error {
	if !slices.Contains(runstate.RunEventKinds, kind) {
		return fmt.Errorf("%w: %q is not in runstate.RunEventKinds", errInvalidEventKind, kind)
	}
	return appendEventTx(ctx, tx, team, string(ref.RunID), string(ref.NodeID), kind, payload, now, true, stateSeq)
}

func checkApprovalEdgeTx(ctx context.Context, tx *storeTx, team Team, row runstate.NodeRow, change nodeTransition, now time.Time) error {
	var requested, timeout int64
	var policy string
	var resolved sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT requested_at,timeout_ms,on_timeout,resolved_at FROM approvals WHERE team=? AND run_id=? AND node_id=?`+tx.forUpdate(), team, row.Ref.RunID, row.Ref.NodeID).Scan(&requested, &timeout, &policy, &resolved)
	if err != nil {
		return err
	}
	if resolved.Valid {
		return errors.New("approval already resolved")
	}
	resolution := ""
	approver := change.Actor.Owner.Holder
	if change.Cause == causeApprovalTimeout {
		if timeout <= 0 || time.Unix(0, requested).Add(time.Duration(timeout)*time.Millisecond).After(now) {
			return errors.New("approval deadline not reached")
		}
		if change.Actor.Kind != runstate.ActorReaper {
			if err := checkOwnerTx(ctx, tx, team, change.Actor, string(row.Ref.RunID)); err != nil {
				return err
			}
		}
		if change.To != approvalTimeoutOutcome(policy) {
			return errors.New("approval timeout verdict mismatch")
		}
		resolution = "timed_out"
	} else {
		principal, err := resolveTeamAuthorityTx(ctx, tx, team, change.Actor.Authority, sameTeam)
		if err != nil {
			return err
		}
		if !slices.Contains(principal.Capability.Grants, capability.Grant("approvals.write")) {
			return holderRefusal()
		}
		if change.Extra.Approval == nil {
			return errors.New("approval decision missing")
		}
		approver = principal.Capability.Subject.ID
		resolution = change.Extra.Approval.Decision
		if (resolution != "approved" && resolution != "denied") || (resolution == "approved") != (change.To == runstate.NodeSuccess) {
			return errors.New("approval decision mismatch")
		}
	}
	comment := ""
	if change.Extra.Approval != nil {
		comment = change.Extra.Approval.Comment
	}
	_, err = tx.execContext(ctx, `UPDATE approvals SET resolved_at=?,resolution=?,approver=?,comment=? WHERE team=? AND run_id=? AND node_id=? AND resolved_at IS NULL`, now.UnixNano(), resolution, approver, comment, team, row.Ref.RunID, row.Ref.NodeID)
	return err
}

func approvalTimeoutOutcome(policy string) runstate.NodeState {
	if policy == "approve" {
		return runstate.NodeSuccess
	}
	return runstate.NodeFailed
}

// safety: a run host settles a claim itself only for its own unstarted self-claim (holder and owner prefix both its
// own, no attempt ever started) whose node or run cancellation is requested; guardOwner checks its live lease.
func ownUnstartedCancellationTx(ctx context.Context, tx *storeTx, team Team, row runstate.NodeRow, actor runstate.Actor) (bool, error) {
	if actor.Kind != runstate.ActorRunHost || actor.Owner.Kind != runstate.OwnerTrigger || actor.CapabilityPrefix == "" || actor.Owner.Holder == "" {
		return false, nil
	}
	if row.Status != runstate.StatusPending || row.ClaimedBy == "" || row.Attempt != 0 || row.StartedAt != nil {
		return false, nil
	}
	// safety: an expired claim is the reaper's, which bills it to its lease expiry rather than to now.
	if row.LeaseExpiresAt == nil || !row.LeaseExpiresAt.After(tx.now(ctx)) {
		return false, nil
	}
	if row.OwnerCapabilityPrefix != actor.CapabilityPrefix || row.ClaimedBy != actor.Owner.Holder || row.Ref.RunID != actor.Owner.RunID {
		return false, nil
	}
	if row.CancelRequestedAt != nil {
		return true, nil
	}
	run, err := readRunTx(ctx, tx, team, string(row.Ref.RunID))
	if err != nil {
		return false, err
	}
	return run.CancelRequestedAt != nil, nil
}
