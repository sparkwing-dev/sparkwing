package launcher

import (
	"context"
	"errors"
	"slices"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	runners "github.com/sparkwing-dev/sparkwing/internal/runners/award"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// LauncherController is the shared wire client's claim and reconciliation boundary.
// Its transport selects EngineOptions.Launcher and retains the launcher's credential.
type LauncherController interface {
	Claim(context.Context, controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error)
	SyncLauncher(context.Context, controllerwire.LauncherSyncRequest) (controllerwire.LauncherSyncResponse, error)
}

// ControllerControl projects controller awards without running source or pipeline code.
type ControllerControl struct {
	client LauncherController
	demand controllerwire.ClaimRequest
}

// NewControllerControl captures only observations; the controller supplies each award's identity.
func NewControllerControl(client LauncherController, demand controllerwire.ClaimRequest) (*ControllerControl, error) {
	if client == nil || demand.RunnerVersion == "" || len(demand.Kinds) == 0 {
		return nil, errors.New("launcher controller requires a client, runner version, unit kinds")
	}
	seen := make(map[capability.UnitKind]bool)
	for _, kind := range demand.Kinds {
		if seen[kind] || (kind != capability.UnitPlan && kind != capability.UnitEval && kind != capability.UnitNode) {
			return nil, errors.New("launcher claims require unique plan, eval or node kinds")
		}
		seen[kind] = true
	}
	demand.Kinds, demand.Labels = slices.Clone(demand.Kinds), slices.Clone(demand.Labels)
	return &ControllerControl{client: client, demand: demand}, nil
}

// Claim delivers a bootstrap once; uncertain transport delivery recovers through lease expiry.
// Its second result is the controller's poll floor, capped at the supported idle interval.
func (c *ControllerControl) Claim(ctx context.Context, namespace string, excludedTeamLabels []string) (*CloudJobAward, time.Duration, error) {
	result := c.claim(ctx, namespace, excludedTeamLabels, 0)
	return result.award, result.pollAfter, result.err
}

func (c *ControllerControl) waitClaim(ctx context.Context, namespace string, excluded []string, wait time.Duration) claimResult {
	return c.claim(ctx, namespace, excluded, wait)
}

func (c *ControllerControl) claim(ctx context.Context, namespace string, excludedTeamLabels []string, wait time.Duration) (result claimResult) {
	if err := context.Cause(ctx); err != nil {
		result.err = err
		return result
	}
	demand := c.demand
	demand.Kinds, demand.Labels = slices.Clone(demand.Kinds), slices.Clone(demand.Labels)
	demand.Wait = wait
	demand.CompactSource = slices.Contains(demand.Kinds, capability.UnitNode)
	demand.JobNamespace = namespace
	demand.ExcludedTeamLabels = slices.Clone(excludedTeamLabels)
	response, err := c.client.Claim(ctx, demand)
	result.pollAfter = min(max(response.PollAfter, 0), controllerwire.MaxHonoredIdleClaimPoll)
	result.immediate = response.Held || response.Claim != nil && result.pollAfter == 0
	if err != nil || response.Claim == nil {
		result.err = err
		return result
	}
	unit := *response.Claim
	binding, err := cloudBinding(unit, capability.DeliveryBootstrap)
	if err != nil {
		result.err = err
		return result
	}
	if !slices.Contains(c.demand.Kinds, unit.Unit) || unit.Capability == "" {
		result.err = errors.New("controller returned an unexpected launcher award")
		return result
	}
	resources := unit.CloudResources
	if resources == nil {
		result.err = errors.New("cloud award is missing its committed allocation")
		return result
	}
	award := &CloudJobAward{LeaseExpiresAt: unit.LeaseExpiresAt, Binding: binding, Bootstrap: []byte(unit.Capability), Engine: unit.Engine, CPUCores: resources.Cores, Memory: resources.MemoryBytes, UpsizeEnabled: unit.CloudUpsizeEnabled}
	if err := validateAward(*award); err != nil {
		result.err = err
		return result
	}
	award.Source, err = cloudSource(unit)
	if err != nil {
		result.err = err
		return result
	}
	captured, err := captureAward(*award)
	if err != nil {
		result.err = err
		return result
	}
	result.award = &captured
	return result
}

func cloudSource(unit controllerwire.ClaimedUnit) (source.Spec, error) {
	if unit.BootstrapSource != nil {
		if unit.Unit != capability.UnitNode || unit.Delivery != capability.DeliveryBootstrap {
			return source.Spec{}, errors.New("compact source requires a bootstrap job award")
		}
		return source.Spec(*unit.BootstrapSource), nil
	}
	if unit.Unit == capability.UnitPlan {
		return source.ForRequest(unit.Request)
	}
	if unit.Accepted == nil || unit.Engine == nil || *unit.Engine != unit.Accepted.Spec.Resolved.Engine {
		return source.Spec{}, errors.New("Cloud execution award does not match its accepted engine and run")
	}
	return source.ForExecution(unit.Accepted.Spec)
}

func cloudBinding(unit controllerwire.ClaimedUnit, delivery capability.DeliveryPurpose) (CloudJobBinding, error) {
	if err := runners.ValidateAward(unit, delivery); err != nil {
		return CloudJobBinding{}, err
	}
	fence := unit.Binding
	binding := CloudJobBinding{UnitID: unit.UnitID, Team: unit.Request.Request.Team, RunID: runspec.RunID(unit.RunID), NodeID: runspec.NodeID(unit.JobID), Holder: fence.Holder, Generation: runspec.ClaimGeneration(fence.Generation), Attempt: runspec.AttemptOrdinal(fence.Attempt), OwnerDeadline: deadlineValue(unit.OwnerDeadline), AttemptDeadline: deadlineValue(unit.AttemptDeadline), ParentCapabilityExpiry: deadlineValue(unit.ParentCapabilityExpiry)}
	switch unit.Unit {
	case capability.UnitPlan:
		binding.Kind = CloudPlan
	case capability.UnitNode:
		binding.Kind = CloudWork
	case capability.UnitEval:
		binding.Kind, binding.SourceNodeID, binding.SourceGeneration = CloudEval, runspec.NodeID(unit.JobID), runspec.ClaimGeneration(unit.SourceGeneration)
		binding.Generation, binding.Holder = runspec.ClaimGeneration(fence.Expansion.Generation), fence.Expansion.Holder
	default:
		return CloudJobBinding{}, errors.New("controller returned a non-Cloud unit")
	}
	return binding, nil
}

func deadlineValue(value *time.Time) time.Time {
	if value == nil {
		return time.Time{}
	}
	return *value
}

// Sync reconstructs decisions from persisted identity, without recovering or minting a bootstrap.
func (c *ControllerControl) Sync(ctx context.Context, observations []CloudJobObservation) ([]CloudJobState, error) {
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	request := controllerwire.LauncherSyncRequest{}
	byJob, byAward, activated := make(map[string]int), make(map[capability.LeaseRef]int), make(map[capability.LeaseRef]bool)
	for i, observation := range observations {
		if observation.Binding.UnitID == "" || observation.JobName != jobName(observation.Binding) {
			return nil, errors.New("Cloud observation is missing its persisted unit, Job or node identity")
		}
		if _, ok := byJob[observation.JobName]; ok {
			return nil, errors.New("duplicate Cloud Job observation")
		}
		if observation.Capacity == nil && (observation.NodeUID == "" || observation.ReservationID == "" && (observation.JobNamespace == "" || observation.JobUID == "") || observation.ReservationID != "" && (observation.JobNamespace != "" || observation.JobUID != "")) {
			return nil, errors.New("Cloud observation requires its local Job or reservation identity")
		}
		observed := capability.LauncherObservation{Award: observation.Binding.LeaseRef(), Reservation: observation.ReservationID != "", Rejected: observation.Rejected, Startup: observation.Startup}
		if err := observed.Validate(); err != nil {
			return nil, err
		}
		if _, ok := byAward[observed.Award]; ok {
			return nil, errors.New("duplicate Cloud award observation")
		}
		byJob[observation.JobName], byAward[observed.Award] = i, i
		if observation.Capacity != nil {
			failed := observation.Capacity.Unconfigured || observation.Capacity.Unavailable
			if observation.Capacity.Ceiling != nil && !observation.Capacity.Unconfigured || observation.Capacity.PodUID == "" && !failed || observation.NodeUID != "" || observation.ReservationID != "" || observation.JobUID != "" || observation.JobNamespace != "" || observation.Activation != nil || observation.Rejected {
				return nil, errors.New("capacity observation cannot supply an execution placement")
			}
			request.Capacity = append(request.Capacity, controllerwire.LauncherCapacityObservation{Award: observed.Award, Unconfigured: observation.Capacity.Unconfigured, Unavailable: observation.Capacity.Unavailable, Ceiling: observation.Capacity.Ceiling})
		} else {
			request.Observed = append(request.Observed, observed)
			if r := observation.Activation; r != nil {
				if r.Award != observed.Award || r.NodeUID != observation.NodeUID || r.JobName != observation.JobName || r.Team != observation.Binding.Team || r.NodeName == "" || r.ReservationID == "" || observation.ReservationID != "" || observation.Rejected {
					return nil, errors.New("activation does not match the execution reservation")
				}
				activated[r.Award] = true
				request.Activations = append(request.Activations, capability.LauncherActivation{Award: r.Award, NodeUID: r.NodeUID, ReservationID: r.ReservationID, Capacity: &capability.CloudCapacityGrant{RequestedClass: "sparkwing-" + r.RequestedClass + "cpu", GrantedClass: "sparkwing-" + r.GrantedClass + "cpu", WaitedForFreshNode: r.WaitedForFreshNode}})
			}
		}
		if !observation.Unheld {
			request.Preparing = append(request.Preparing, observed.Award)
		}
	}
	if len(observations) == 0 {
		return nil, nil
	}
	if len(request.Activations) > 0 {
		request.CompactActivations = true
	}
	response, err := c.client.SyncLauncher(ctx, request)
	if ceilingFieldRejected(err, request.Observed) && withoutCeilings(request.Capacity) {
		response, err = c.client.SyncLauncher(ctx, request)
	}
	if err != nil {
		return nil, err
	}
	if (!request.CompactActivations || len(activated) == 0) && response.ActivatedV1 != nil {
		return nil, &apierr.Error{Code: apierr.ProtocolError, Message: "controller sync returned unsolicited compact activations"}
	}
	if len(response.Deferred)+len(response.ActivatedV1)+len(response.Awards)+len(response.Retired) != len(observations) {
		return nil, &apierr.Error{Code: apierr.ProtocolError, Message: "controller sync omitted or added Cloud Job decisions"}
	}
	states := make([]CloudJobState, len(observations))
	for _, compact := range response.ActivatedV1 {
		if err := compact.Validate(); err != nil {
			return nil, &apierr.Error{Code: apierr.ProtocolError, Message: err.Error()}
		}
		if !activated[compact.Award] {
			return nil, &apierr.Error{Code: apierr.ProtocolError, Message: "controller sync returned compact activation for unactivated award"}
		}
		binding := cloudActivatedBinding(compact)
		fence := binding.LeaseRef()
		i, ok := byAward[fence]
		if !ok || states[i].Binding.UnitID != "" || !sameBinding(binding, observations[i].Binding) {
			return nil, errors.Join(&apierr.Error{Code: apierr.ProtocolError, Message: errAwardMismatch.Error()}, errAwardMismatch)
		}
		resources := compact.CloudResources
		states[i] = CloudJobState{Binding: observations[i].Binding, Resources: &resources, LeaseExpiresAt: compact.LeaseExpiresAt}
	}
	for _, unit := range response.Awards {
		if unit.Capability != "" {
			return nil, &apierr.Error{Code: apierr.ProtocolError, Message: "controller sync unexpectedly returned credential material"}
		}
		binding, err := cloudBinding(unit, capability.DeliveryBootstrap)
		if err != nil {
			return nil, &apierr.Error{Code: apierr.ProtocolError, Message: err.Error()}
		}
		fence := binding.LeaseRef()
		i, ok := byAward[fence]
		if !ok || states[i].Binding.UnitID != "" || !sameBinding(binding, observations[i].Binding) {
			return nil, errors.Join(&apierr.Error{Code: apierr.ProtocolError, Message: errAwardMismatch.Error()}, errAwardMismatch)
		}
		states[i].Binding, states[i].Resources, states[i].LeaseExpiresAt = observations[i].Binding, unit.CloudResources, unit.LeaseExpiresAt
	}
	for _, fence := range response.Deferred {
		i, ok := byAward[fence]
		if !ok || states[i].Binding.UnitID != "" {
			return nil, errors.Join(&apierr.Error{Code: apierr.ProtocolError, Message: errAwardMismatch.Error()}, errAwardMismatch)
		}
		states[i] = CloudJobState{Binding: observations[i].Binding, Deferred: true}
	}
	for _, fence := range response.Retired {
		i, ok := byAward[fence]
		if !ok || states[i].Binding.UnitID != "" {
			return nil, &apierr.Error{Code: apierr.ProtocolError, Message: "controller sync returned unknown or contradictory award retirement"}
		}
		states[i] = CloudJobState{Binding: observations[i].Binding, Delete: true}
	}
	return states, nil
}

func cloudActivatedBinding(compact controllerwire.LauncherActivatedWorkV1) CloudJobBinding {
	return CloudJobBinding{
		Kind:                   CloudWork,
		UnitID:                 compact.Award.ID,
		Team:                   compact.Team,
		RunID:                  runspec.RunID(compact.RunID),
		NodeID:                 runspec.NodeID(compact.JobID),
		Holder:                 compact.Award.Holder,
		Generation:             runspec.ClaimGeneration(compact.Award.Generation),
		Attempt:                runspec.AttemptOrdinal(compact.Attempt),
		OwnerDeadline:          deadlineValue(compact.OwnerDeadline),
		AttemptDeadline:        deadlineValue(compact.AttemptDeadline),
		ParentCapabilityExpiry: deadlineValue(compact.ParentCapabilityExpiry),
	}
}

var _ CloudControl = (*ControllerControl)(nil)

func ceilingFieldRejected(err error, observed []capability.LauncherObservation) bool {
	var refused *apierr.Error
	if !errors.As(err, &refused) || refused.Code != apierr.BadRequest {
		return false
	}
	if len(refused.Details) != 0 {
		return refused.Details[hosterr.DetailUnknownField] == "ceiling"
	}
	// safety: older controllers reject unknown fields before reconciliation without naming the field.
	// Their decoder also rejects startup timing, so a batch carrying it cannot identify a ceiling rejection.
	return refused.Message == "invalid engine request: body has a field this endpoint does not accept" &&
		!slices.ContainsFunc(observed, func(observation capability.LauncherObservation) bool {
			return observation.Startup != nil
		})
}

func withoutCeilings(capacity []controllerwire.LauncherCapacityObservation) bool {
	stripped := false
	for i := range capacity {
		stripped = stripped || capacity[i].Ceiling != nil
		capacity[i].Ceiling = nil
	}
	return stripped
}
