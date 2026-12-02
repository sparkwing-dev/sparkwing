package controller

import (
	"context"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
)

// EngineController applies authorized operations through store transactions.
type EngineController struct {
	authority         engineAuthority
	cancelCommitted   func()
	planAccepted      func(store.Team)
	operator          AuthorityRevoker
	authorization     routepolicy.Authorization
	RunnerPolicy      RunnerAdmissionPolicy
	LocalRunnerPolicy RunnerAdmissionPolicy
	VersionPolicy     *SignedEngineVersionPolicy
	Units             UnitRenewer
	Launcher          LauncherSyncReader
	ResolveTenant     func(context.Context, store.Team) (TenantHandle, error)
	ResolveOperator   func(context.Context) (AuthorityRevoker, error)
	ProjectScheduling func(store.RunSnapshot) (store.ScheduleSnapshot, error)
	ReadRunStatus     func(context.Context, store.Team, string) (RunStatusFacts, error)
	// ClaimWake lets an empty untargeted claim that asks to wait be held until
	// work may have arrived. Nil answers non-Cloud claims at once.
	ClaimWake    ClaimWake
	launcherWake ClaimWake
}

// ClaimWake reports when held claims should search again. It must see every
// write that can make work claimable, so only a controller that is its store's
// sole writer may supply one.
type ClaimWake interface {
	NextCommit() <-chan struct{}
	NextGroupWaitDeadline(ctx context.Context, team store.Team, after time.Time) (time.Time, bool, error)
}

// ReconcileJob uses C1 ReconcileRequest and returns its persisted node and claim.
func (s *EngineController) ReconcileJob(ctx context.Context, authorized capability.Authorized, body controllerwire.ReconcileRequest) (controllerwire.ReconcileResponse, error) {
	actor := engineActor(authorized)
	tenant, err := s.runTransactions(ctx, authorized.Target.Team)
	if err != nil {
		return controllerwire.ReconcileResponse{}, err
	}
	request := store.ReconcileRequest{Ref: runspec.NodeRef{RunID: runspec.RunID(authorized.Target.RunID), NodeID: runspec.NodeID(authorized.Target.NodeID)}, Actor: actor, Policy: runstate.SourcePolicy(body.Policy), MaterializeOnly: body.MaterializeOnly}
	if body.Source != nil {
		source := reconcileSourceForStore(*body.Source)
		request.Source = &source
	}
	result, err := tenant.ReconcileNode(ctx, request)
	if err != nil {
		return controllerwire.ReconcileResponse{}, err
	}
	response := controllerwire.ReconcileResponse{Kind: string(result.Kind), Job: executionJob(result.Node)}
	if result.Source != nil {
		source := engineReuseSource(*result.Source)
		response.Source = &source
	}
	if result.Claim == nil {
		return response, nil
	}
	if body.FenceOnly {
		fence, err := s.reconciledFence(ctx, authorized.Target.Team, result)
		if err != nil {
			return controllerwire.ReconcileResponse{}, err
		}
		response.Fence = &fence
		return response, nil
	}
	claim, err := s.claimedUnit(ctx, store.UnitClaim{Team: store.Team(authorized.Target.Team), Kind: capability.UnitNode, RunID: string(request.Ref.RunID), NodeID: string(request.Ref.NodeID), Award: *result.Claim, Bearer: result.Bearer})
	if err != nil {
		return controllerwire.ReconcileResponse{}, err
	}
	response.Claim = &claim
	return response, nil
}

func (s *EngineController) reconciledFence(ctx context.Context, team string, result runstate.ReconciledNode) (controllerwire.ReconcileFence, error) {
	principal, err := s.authority.ResolveAuthority(ctx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: result.Claim.CapabilityPrefix})
	if err != nil {
		return controllerwire.ReconcileFence{}, err
	}
	c := principal.Capability
	row, claim := result.Node, result.Claim
	if c.Team != team || c.Unit != capability.UnitNode || c.Purpose != capability.PurposeWork || c.Delivery != capability.DeliveryDirect || c.UnitID == "" ||
		c.Binding.Kind != capability.BindingNode || c.Binding.RunID != string(row.Ref.RunID) || c.Binding.NodeID != string(row.Ref.NodeID) ||
		c.Binding.Holder != row.ClaimedBy || c.Binding.Holder != claim.Holder || c.Binding.Attempt != int64(row.AwardedAttempt()) ||
		runspec.ClaimGeneration(c.Binding.Generation) != row.Generation || row.Generation != claim.Generation ||
		c.Prefix != row.CapabilityPrefix || c.Prefix != claim.CapabilityPrefix || c.Binding.Expansion != nil ||
		row.LeaseExpiresAt == nil || claim.LeaseExpiresAt.IsZero() || !claim.LeaseExpiresAt.Equal(*row.LeaseExpiresAt) || len(result.Bearer) == 0 {
		return controllerwire.ReconcileFence{}, invalidEngineBody("reconciliation award differs from its persisted job fence")
	}
	return controllerwire.ReconcileFence{
		Unit: c.Unit, RunID: c.Binding.RunID, JobID: c.Binding.NodeID, Binding: c.Binding,
		Capability: string(result.Bearer), LeaseExpiresAt: claim.LeaseExpiresAt,
	}, nil
}

// Claim checks signed runner policy and registered capacity before awarding work.
func (s *EngineController) Claim(ctx context.Context, authorized capability.Authorized, body controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error) {
	return s.claim(ctx, authorized, body)
}

// SyncLauncher returns only this launcher's held awards, with bearer material omitted.
func (s *EngineController) SyncLauncher(ctx context.Context, authorized capability.Authorized, body controllerwire.LauncherSyncRequest) (controllerwire.LauncherSyncResponse, error) {
	return s.syncLauncher(ctx, authorized, body)
}

// Exchange consumes the authenticated bootstrap once and returns its original unit policy.
func (s *EngineController) Exchange(ctx context.Context, authorized capability.Authorized) (controllerwire.ExchangeResponse, error) {
	return s.exchange(ctx, authorized)
}

// Cross-team claims and credential exchange resolve authority before tenant selection.
type engineAuthority interface {
	capability.AuthorityResolver
	capability.AuthenticationReader
	ReadClaimProfile(context.Context, capability.AuthorityRef) (match.Profile, error)
	RecordRunnerPoll(context.Context, store.UnitDemand) error
	ClaimUnit(context.Context, store.UnitDemand) (store.UnitClaim, error)
	CloudAwardResources(context.Context, capability.AuthorityRef) (*match.Resources, error)
	CloudUpsizeEnabled(context.Context) (bool, error)
	ExchangeCapability(context.Context, capability.ExchangeSpec) (capability.Issued, error)
	DelegateCapability(context.Context, capability.DelegateSpec) (capability.Issued, error)
	ResupplyHereSecrets(context.Context, capability.AuthorityRef, map[string]string) error
}
