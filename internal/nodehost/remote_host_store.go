package nodehost

import (
	"context"
	"errors"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	controllerclient "github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// PrivateHostState supplies award-bound execution state.
type PrivateHostState interface {
	ownerDebugStore
	MayStart(context.Context, runstate.CapacityBinding, runstate.Actor) (runstate.AcquireSlotResponse, error)
	ReleaseEvaluation(context.Context, runspec.NodeRef, runstate.Actor) (runstate.Applied, error)
	RelinquishStart(context.Context, runstate.CapacityBinding, runstate.Actor) error
	ReadSnapshot(context.Context, string) (runstate.RunSnapshot, error)
	ReadNode(context.Context, runspec.NodeRef) (runstate.NodeRow, error)
	TransitionRun(context.Context, runstate.RunTransition) (runstate.Applied, error)
	TransitionNode(context.Context, runspec.NodeRef, runstate.Actor, runstate.NodeCommandPayload) (runstate.Applied, error)
}

// RemoteHostStore joins authenticated execution state with shared controller operations.
type RemoteHostStore struct {
	PrivateHostState
	*RemoteOwnerStore
	controller   controllerwire.Controller
	unit         string
	executing    func() bool
	LocalSecrets map[string]string
	Finish       func(context.Context, runstate.FinishRunRequest) (runstate.Applied, error)
}

// NewRemoteHostStore constructs an award-bound state adapter.
func NewRemoteHostStore(controller controllerwire.Controller, private PrivateHostState, unit string, executing func() bool) (*RemoteHostStore, error) {
	if controller == nil || private == nil || unit == "" || executing == nil {
		return nil, errors.New("host state requires an awarded controller, private execution state, unit identity and compute activity")
	}
	return &RemoteHostStore{
		PrivateHostState: private, RemoteOwnerStore: &RemoteOwnerStore{Controller: controller},
		controller: controller, unit: unit, executing: executing,
	}, nil
}

func (s *RemoteHostStore) AcceptPlan(ctx context.Context, request store.PlanAcceptance) (store.AcceptedPlan, error) {
	body := controllerwire.PlanSubmission{Declarations: request.Seal.Declarations, Resolved: request.Seal.Resolved, Plan: request.Seal.Plan, Hook: request.Seal.Request.Request.Hook}
	var response controllerwire.PlanAccepted
	err := controllerclient.RetryHeldRequest(ctx, s.controller, func(ctx context.Context) error {
		var err error
		response, err = s.controller.AcceptPlan(ctx, request.RunID, body)
		return err
	})
	if err != nil {
		return store.AcceptedPlan{}, err
	}
	return store.AcceptedPlan{
		Spec: response.Spec, Plan: response.Plan, PlanHash: string(response.PlanHash),
		Replayed: response.Replayed,
	}, nil
}

func (s *RemoteHostStore) RecordStep(ctx context.Context, report store.StepReport) error {
	controller := s.controller
	if nodes, ok := s.PrivateHostState.(interface {
		NodeController(context.Context, runspec.NodeRef) (controllerwire.Controller, error)
	}); ok {
		var err error
		controller, err = nodes.NodeController(ctx, runspec.NodeRef{RunID: runspec.RunID(report.Attempt.RunID), NodeID: runspec.NodeID(report.Attempt.NodeID)})
		if err != nil {
			return err
		}
	}
	return controller.RecordStep(ctx, report.Attempt.RunID, report.Attempt.NodeID, controllerwire.StepReportRequest{
		StepID: report.StepID, State: report.State, SourceAttempt: report.Attempt.Attempt,
		MaskedError: report.MaskedError, StartedAt: report.StartedAt, FinishedAt: report.FinishedAt,
	})
}

func (s *RemoteHostStore) FinishRunAndUnit(ctx context.Context, request runstate.FinishRunRequest) (runstate.Applied, error) {
	change := request.Transition
	if request.Unit != change.Actor.Owner {
		return runstate.Applied{}, errors.New("host finish requires its owner")
	}
	if s.Finish != nil {
		return s.Finish(ctx, request)
	}
	if change.Cause != runstate.RunFinish {
		return runstate.Applied{}, errors.New("host finish requires a supported terminal cause")
	}
	body := controllerwire.FinishRequest{Reason: change.Reason}
	if change.MaskedError != "" {
		body.Error = &apierr.Error{Code: hosterr.Internal, Message: change.MaskedError}
	}
	response, err := s.controller.Finish(ctx, string(change.RunID), body)
	if err != nil {
		return runstate.Applied{}, err
	}
	return runstate.Applied{
		Outcome: runstate.RunState(response.Outcome), Reason: response.Reason,
		Replayed: response.Replayed, CancelRequested: response.CancelRequested, StateSeq: response.StateSeq,
		Generation: runspec.ClaimGeneration(response.Generation), Attempt: runspec.AttemptOrdinal(response.Attempt),
	}, nil
}

func (s *RemoteHostStore) RenewOwner(ctx context.Context, _ runstate.Actor, executing bool) (runstate.LeaseBeat, error) {
	return s.renew(ctx, executing)
}

func (s *RemoteHostStore) RenewNodeClaim(ctx context.Context, ref runspec.NodeRef, actor runstate.Actor) (runstate.LeaseBeat, error) {
	if nodes, ok := s.PrivateHostState.(interface {
		RenewNode(context.Context, runspec.NodeRef, runstate.Actor, bool) (runstate.LeaseBeat, error)
	}); ok {
		// safety: a node claim bills from the node row the controller reads under the renewal, so the host sends no
		// executing claim it would first need a budgeted read to make true.
		return nodes.RenewNode(ctx, ref, actor, false)
	}
	return s.renew(ctx, s.executing())
}

func (s *RemoteHostStore) renew(ctx context.Context, executing bool) (runstate.LeaseBeat, error) {
	request := controllerwire.RenewalRequest{Executing: executing, LocalSecrets: s.LocalSecrets}
	response, err := s.controller.Renew(ctx, s.unit, request)
	if err != nil {
		return runstate.LeaseBeat{}, err
	}
	return runstate.LeaseBeat{
		ExpiresAt: response.ExpiresAt, CancelRequested: response.CancelRequested, CancelReason: response.CancelReason,
		Watched: response.Watched, WatchedNodes: response.WatchedJobs,
	}, nil
}

var _ NativeHostStore = (*RemoteHostStore)(nil)

func (s *RemoteHostStore) ReadReplayMembership(ctx context.Context) (runstate.ReplayMembership, bool, error) {
	if reader, ok := s.PrivateHostState.(replayMembershipReader); ok {
		return reader.ReadReplayMembership(ctx)
	}
	return runstate.ReplayMembership{}, false, nil
}

func (s *RemoteHostStore) ReadSnapshot(ctx context.Context, run string) (store.RunSnapshot, error) {
	if owner, ok := s.PrivateHostState.(interface {
		ReadOwnerRows(context.Context, string) (runstate.RunSnapshot, error)
	}); ok && s.unit == string(capability.UnitTrigger) {
		snapshot, err := owner.ReadOwnerRows(ctx, run)
		return storeSnapshot(snapshot), err
	}
	snapshot, err := s.PrivateHostState.ReadSnapshot(ctx, run)
	return storeSnapshot(snapshot), err
}

// safety: refreshOwnerSnapshot gives scheduling its own projection, so concurrent
// readers cannot mutate its row slice while decisions are being made.
func refreshOwnerSnapshot(ctx context.Context, reader stateReader, run string, snapshot *store.RunSnapshot) error {
	if reader, ok := reader.(interface {
		refreshSnapshot(context.Context, string, *store.RunSnapshot) error
	}); ok {
		return reader.refreshSnapshot(ctx, run, snapshot)
	}
	next, err := reader.ReadSnapshot(ctx, run)
	if err == nil {
		*snapshot = next
	}
	return err
}

func (s *RemoteHostStore) refreshSnapshot(ctx context.Context, run string, snapshot *store.RunSnapshot) error {
	if owner, ok := s.PrivateHostState.(*controllerclient.LocalHostClient); ok && s.unit == string(capability.UnitTrigger) {
		held := snapshot.ExecutionSnapshot()
		err := owner.RefreshOwnerRows(ctx, run, &held)
		*snapshot = storeSnapshot(held)
		return err
	}
	next, err := s.ReadSnapshot(ctx, run)
	if err == nil {
		*snapshot = next
	}
	return err
}

func storeSnapshot(snapshot runstate.RunSnapshot) store.RunSnapshot {
	return store.RunSnapshot{Run: store.RunRow{Execution: snapshot.Run.Execution, Team: store.Team(snapshot.Run.Team)}, Nodes: snapshot.Nodes, Expansions: snapshot.Expansions, StoreNow: snapshot.StoreNow, OwnerRows: snapshot.OwnerRows}
}

func (s *RemoteHostStore) TransitionNode(ctx context.Context, command store.NodeCommand) (runstate.Applied, error) {
	ref, actor := store.NodeCommandAuthority(command)
	payload, err := store.NodeCommandPayloadFor(command)
	if err != nil {
		return runstate.Applied{}, err
	}
	return transitionWithinLease(ctx, func(ctx context.Context) (runstate.Applied, error) {
		return s.PrivateHostState.TransitionNode(ctx, ref, actor, payload)
	})
}

// safety: the one layer that retries a rate-limited node transition; the client does not. It stops one lease
// length after the first refusal and bounds each request by that deadline too, because a context the lease
// keeper does not own never ends.
func transitionWithinLease(ctx context.Context, send func(context.Context) (runstate.Applied, error)) (runstate.Applied, error) {
	applied, err := send(ctx)
	if _, limited := rateLimitedDelay(err, 0); !limited {
		return applied, err
	}
	bounded, cancel := context.WithTimeout(ctx, limits.DefaultLease)
	defer cancel()
	for attempt := 0; ; attempt++ {
		delay, limited := rateLimitedDelay(err, attempt)
		if !limited {
			return applied, err
		}
		if deadline, _ := bounded.Deadline(); time.Now().Add(delay).After(deadline) {
			return applied, err
		}
		if err := executorWait(bounded, delay); err != nil {
			return runstate.Applied{}, err
		}
		applied, err = send(bounded)
	}
}

func rateLimitedDelay(err error, attempt int) (time.Duration, bool) {
	var failure *apierr.Error
	if !errors.As(err, &failure) || failure.Code != hosterr.RateLimited {
		return 0, false
	}
	advised, _ := hosterr.RetryDelay(err)
	// safety: jitter above the whole-second advice keeps nodes refused together from returning in the same instant.
	return max(controllerclient.RetryBackoff(attempt, time.Second), advised+controllerclient.RetryJitter(attempt)), true
}
