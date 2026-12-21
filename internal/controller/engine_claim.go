package controller

import (
	"context"
	"errors"
	"slices"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/engine"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	runners "github.com/sparkwing-dev/sparkwing/internal/runners/award"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/match"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const (
	cloudClaimSearchInterval  = 250 * time.Millisecond
	repeatedClaimDeadlineWait = 10 * time.Millisecond
)

// RunnerAdmissionPolicy checks server-owned software policy before a new award.
// Renewals do not call it because an existing runner must remain able to drain.
type RunnerAdmissionPolicy interface {
	CheckRunner(context.Context, string) error
}

// SignedRunnerAdmission uses the engine owner's verified index and runner policy.
type SignedRunnerAdmission struct {
	Resolver *engine.Resolver
}

// CheckRunner applies runner release policy for configured release builds.
func (p *SignedRunnerAdmission) CheckRunner(ctx context.Context, version string) error {
	if p.Resolver == nil {
		return &apierr.Error{Code: hosterr.Unavailable, Message: "runner version policy is unavailable"}
	}
	now := time.Now().UTC()
	index, err := p.Resolver.Index(ctx, now)
	if err != nil {
		return err
	}
	_, err = engine.EvaluateRunner(index.Index, version, now)
	return err
}

// CheckRunner revalidates the claimant and selects version policy from its persisted subject.
func (s *EngineController) CheckRunner(ctx context.Context, authority capability.AuthorityRef, version string) (capability.Principal, error) {
	if s.authority == nil || s.RunnerPolicy == nil {
		return capability.Principal{}, &apierr.Error{Code: hosterr.Unavailable, Message: "claim enrollment and runner policy are not configured"}
	}
	principal, err := s.authority.ResolveAuthority(ctx, authority)
	if err != nil {
		return capability.Principal{}, err
	}
	// safety: only an operator issues a service launcher token, and that launcher is the signed service image
	// the deploy workflow built, so its own version is not a release to look up. Every job it starts still
	// checks the run's engine against the signed index before executing pipeline code.
	if capability.CloudLauncher(principal.Capability) {
		return principal, nil
	}
	policy := s.RunnerPolicy
	if principal.Capability.Subject.Kind == capability.SubjectLocal && s.LocalRunnerPolicy != nil {
		policy = s.LocalRunnerPolicy
	}
	return principal, policy.CheckRunner(ctx, version)
}

type cloudClaimInputReader interface {
	ReadCloudClaimInputs(context.Context, capability.AuthorityRef) (capability.Principal, match.Profile, bool, error)
}

func (s *EngineController) readClaimInputs(ctx context.Context, p capability.Principal, version string) (capability.Principal, match.Profile, error) {
	// safety: the route principal selects a read method only; that method revalidates Cloud enrollment.
	if reader, ok := s.authority.(cloudClaimInputReader); ok && s.RunnerPolicy != nil && capability.CloudLauncher(p.Capability) {
		principal, profile, shared, err := reader.ReadCloudClaimInputs(ctx, p.Authority)
		if shared || err != nil {
			return principal, profile, err
		}
	}
	principal, err := s.CheckRunner(ctx, p.Authority, version)
	if err != nil {
		return capability.Principal{}, match.Profile{}, err
	}
	profile, err := s.authority.ReadClaimProfile(ctx, principal.Authority)
	return principal, profile, err
}

func (s *EngineController) claim(ctx context.Context, authorized capability.Authorized, body controllerwire.ClaimRequest) (controllerwire.ClaimResponse, error) {
	if authorized.Principal.Authority.Kind != capability.AuthorityCapability || authorized.Principal.Authority.ID == "" || authorized.Principal.Authority.ID != authorized.Principal.Capability.Prefix {
		return controllerwire.ClaimResponse{}, invalidEngineBody("claim requires capability authority")
	}
	if body.RunnerVersion == "" {
		return controllerwire.ClaimResponse{}, invalidEngineBody("claim requires a runner version")
	}
	if len(body.Kinds) == 0 {
		return controllerwire.ClaimResponse{}, invalidEngineBody("claim requires unit kinds")
	}
	principal, profile, err := s.readClaimInputs(ctx, authorized.Principal, body.RunnerVersion)
	if err != nil {
		return controllerwire.ClaimResponse{}, err
	}
	body.RunID = authorized.Target.RunID
	target, err := engineClaimTarget(body)
	if err != nil {
		return controllerwire.ClaimResponse{}, err
	}
	if principal.Capability.Purpose == capability.PurposeHere || principal.Capability.Subject.Kind == capability.SubjectMachine && principal.Capability.Binding.Kind == capability.BindingNone {
		profile.OS, profile.Arch = body.OS, body.Arch
	}
	c := principal.Capability
	if c.Subject.Kind == capability.SubjectLocal {
		// safety: the local controller owns its machine's configured labels, so a claim over the
		// socket advertises those rather than whatever the request names.
		body.Labels = profile.Labels
	}
	if (len(body.ExcludedTeamLabels) > 0 || body.JobNamespace != "") && !capability.Launcher(c) {
		return controllerwire.ClaimResponse{}, invalidEngineBody("only a launcher can report its job namespace or exclude faulted teams")
	}
	if len(body.ExcludedTeamLabels) > 0 && body.JobNamespace == "" {
		return controllerwire.ClaimResponse{}, invalidEngineBody("faulted team labels require the job namespace")
	}
	machine := c.Subject.Kind == capability.SubjectMachine && (c.Binding.Kind == capability.BindingNone || c.Binding.Kind == capability.BindingPush)
	if c.Purpose == capability.PurposeHere || machine || c.Subject.Kind == capability.SubjectLocal || c.Subject.Kind == capability.SubjectService && slices.Contains(c.Grants, capability.ClaimsLaunch) {
		if err := s.authority.RecordRunnerPoll(ctx, store.UnitDemand{MaxConcurrent: body.MaxConcurrent, FreeSlots: body.FreeSlots, CapabilityPrefix: c.Prefix, Kinds: slices.Clone(body.Kinds), Labels: body.Labels, OS: profile.OS, Arch: profile.Arch}); err != nil {
			return controllerwire.ClaimResponse{}, err
		}
	}
	wake := s.ClaimWake
	if wake == nil && capability.CloudLauncher(c) {
		wake = s.launcherWake
	}
	var held time.Time
	if wake != nil && target == nil && body.Wait > 0 {
		held = time.Now().Add(min(body.Wait, controllerwire.MaxClaimWait))
	}
	var claim store.UnitClaim
	var previousDeadline time.Time
	for {
		var committed <-chan struct{}
		searched := time.Now()
		if !held.IsZero() {
			// safety: taken before the search, so a commit racing it still wakes the hold.
			committed = wake.NextCommit()
		}
		claim, err = s.authority.ClaimUnit(ctx, store.UnitDemand{WakeFor: held.Sub(searched), FreeSlots: body.FreeSlots, CapabilityPrefix: principal.Capability.Prefix, Kinds: body.Kinds, Labels: slices.Clone(body.Labels), JobNamespace: body.JobNamespace, ExcludedTeamLabels: slices.Clone(body.ExcludedTeamLabels), Target: target, OS: profile.OS, Arch: profile.Arch, Kubernetes: body.Kubernetes})
		if target != nil || !errors.Is(err, store.ErrNotFound) {
			break
		}
		if !held.IsZero() {
			again := awaitClaimable(ctx, committed, held, searched, claim, previousDeadline, capability.CloudLauncher(c))
			previousDeadline = claim.WakeAt
			if again {
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			return controllerwire.ClaimResponse{}, err
		}
		observeEmptyClaim(principal.Capability)
		return controllerwire.ClaimResponse{Held: !held.IsZero()}, nil
	}
	var refused *store.InsufficientCreditsError
	if errors.As(err, &refused) {
		return controllerwire.ClaimResponse{}, creditsRefusal(refused)
	}
	if err != nil {
		return controllerwire.ClaimResponse{}, err
	}
	unit, err := s.claimedUnitProjected(ctx, claim, body.CompactSource && capability.CloudLauncher(c), false)
	if err != nil {
		return controllerwire.ClaimResponse{}, err
	}
	return controllerwire.ClaimResponse{Claim: &unit}, nil
}

// perf: park until a commit, an eligibility deadline or the request's wait limit.
func awaitClaimable(ctx context.Context, committed <-chan struct{}, until, searched time.Time, claim store.UnitClaim, previousDeadline time.Time, cloud bool) bool {
	now := time.Now()
	if !now.Before(until) {
		return false
	}
	lapse := until
	var earliest time.Time
	if cloud {
		earliest = searched.Add(cloudClaimSearchInterval)
	}
	if !claim.WakeAt.IsZero() {
		if claim.WakeAt.Equal(previousDeadline) {
			// safety: a coarse or slow store clock can report the same edge on a retry.
			earliest = laterClaimTime(earliest, now.Add(repeatedClaimDeadlineWait))
		}
		if next := now.Add(claim.WakeAfter); next.Before(lapse) {
			lapse = next
		}
	}
	next := laterClaimTime(lapse, earliest)
	if until.Before(next) {
		next = until
	}
	timer := time.NewTimer(time.Until(next))
	defer timer.Stop()
	select {
	case <-committed:
		if !time.Now().Before(earliest) {
			return time.Now().Before(until)
		}
		if until.Before(earliest) {
			earliest = until
		}
		timer.Reset(time.Until(earliest))
		select {
		case <-timer.C:
			return time.Now().Before(until)
		case <-ctx.Done():
			return false
		}
	case <-timer.C:
		return time.Now().Before(until)
	case <-ctx.Done():
		return false
	}
}

func laterClaimTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func engineClaimTarget(body controllerwire.ClaimRequest) (*store.UnitRef, error) {
	if body.RunID == "" {
		if body.JobID != "" {
			return nil, invalidEngineBody("named job requires a run")
		}
		return nil, nil
	}
	target := &store.UnitRef{RunID: runspec.RunID(body.RunID)}
	switch {
	case body.JobID != "":
		target.Kind, target.NodeID = capability.UnitNode, runspec.NodeID(body.JobID)
	case slices.Contains(body.Kinds, capability.UnitTrigger) && !slices.Contains(body.Kinds, capability.UnitPlan):
		target.Kind = capability.UnitTrigger
	case slices.Contains(body.Kinds, capability.UnitPlan) && !slices.Contains(body.Kinds, capability.UnitTrigger):
		target.Kind = capability.UnitPlan
	default:
		return nil, invalidEngineBody("named owner claim requires a trigger or plan kind")
	}
	return target, nil
}

func (s *EngineController) claimedUnit(ctx context.Context, claim store.UnitClaim) (controllerwire.ClaimedUnit, error) {
	return s.claimedUnitProjected(ctx, claim, false, false)
}

func (s *EngineController) claimedUnitProjected(ctx context.Context, claim store.UnitClaim, compact, compactExchange bool) (controllerwire.ClaimedUnit, error) {
	principal, err := s.authority.ResolveAuthority(ctx, capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: claim.Award.CapabilityPrefix})
	if err != nil {
		return controllerwire.ClaimedUnit{}, err
	}
	tenant, err := s.tenantForTeam(ctx, claim.Team)
	if err != nil {
		return controllerwire.ClaimedUnit{}, err
	}
	var run store.ClaimRunDocuments
	var bootstrapSource *source.Spec
	var jobSeal *runspec.JobSeal
	if compactExchange && claim.Kind == capability.UnitNode && principal.Capability.Delivery == capability.DeliveryDirect && principal.Capability.Billing != nil && principal.Capability.Billing.ExecutorClass == store.TierCloud {
		run, jobSeal, err = tenant.ReadCompactExchangeDocuments(ctx, runspec.NodeRef{RunID: runspec.RunID(claim.RunID), NodeID: runspec.NodeID(claim.NodeID)}, claim.Award.CapabilityPrefix)
	}
	if err != nil {
		return controllerwire.ClaimedUnit{}, err
	}
	if jobSeal == nil {
		if compact && claim.Kind == capability.UnitNode && principal.Capability.Delivery == capability.DeliveryBootstrap {
			var projected *runspec.Spec
			run, projected, err = tenant.ReadBootstrapClaimSpec(ctx, claim.RunID)
			if err == nil && projected != nil {
				projectedSource, sourceErr := source.ForExecution(*projected)
				bootstrapSource, err = &projectedSource, sourceErr
			}
		} else if claim.Kind == capability.UnitNode && principal.Capability.Delivery == capability.DeliveryDirect {
			run, err = tenant.ReadClaimRunDocumentsForAward(ctx, claim.RunID, claim.Award.CapabilityPrefix)
		} else {
			run, err = tenant.ReadClaimRunDocuments(ctx, claim.RunID)
		}
	}
	if err != nil {
		return controllerwire.ClaimedUnit{}, err
	}
	var node runstate.NodeRow
	if jobSeal != nil {
		// safety: The compact document read verified the job's execution settings against its proof.
		node.Ref = runspec.NodeRef{RunID: runspec.RunID(claim.RunID), NodeID: runspec.NodeID(claim.NodeID)}
		node.Execution = run.Spec.Resolved.Settings.Jobs[claim.NodeID]
	} else if claim.Kind == capability.UnitNode {
		node, err = tenant.ReadNode(ctx, runspec.NodeRef{RunID: runspec.RunID(claim.RunID), NodeID: runspec.NodeID(claim.NodeID)})
		if err != nil {
			return controllerwire.ClaimedUnit{}, err
		}
	}
	unit := engineReconciledClaim(principal.Capability, runstate.ReconciledNode{Node: node, Claim: &claim.Award, Bearer: claim.Bearer}, run)
	if jobSeal != nil {
		unit.Accepted.JobSeal = jobSeal
	}
	if bootstrapSource != nil {
		projected := controllerwire.BootstrapSource(*bootstrapSource)
		unit.BootstrapSource, unit.Engine = &projected, projected.Engine
	}
	unit.RunID, unit.JobID, unit.SourceGeneration = claim.RunID, claim.NodeID, claim.SourceGeneration
	if unit.OwnerMachine, err = tenant.OwnerMachineClaimant(ctx, principal, claim.RunID); err != nil {
		return controllerwire.ClaimedUnit{}, err
	}
	switch claim.Kind {
	case capability.UnitPlan, capability.UnitEval:
		selectors := run.Request.Request.Options.Requires
		if run.Spec != nil {
			selectors = run.Spec.Resolved.Settings.Options.Requires
		}
		unit.Execution = &runspec.JobExecutionSettings{Requires: selectors}
	}
	unit.CloudResources, err = s.authority.CloudAwardResources(ctx, principal.Authority)
	if err != nil {
		return controllerwire.ClaimedUnit{}, err
	}
	if unit.CloudResources != nil {
		unit.CloudUpsizeEnabled, err = s.authority.CloudUpsizeEnabled(ctx)
		if err != nil {
			return controllerwire.ClaimedUnit{}, err
		}
	}
	if principal.Capability.Delivery == capability.DeliveryDirect && run.Request.Request.Origin != runspec.OriginLocal && len(run.Request.Request.Env.Names) > 0 {
		unit.SubmittedEnv, err = tenant.ReadSubmittedEnvironment(ctx, principal.Authority)
		if err != nil {
			return controllerwire.ClaimedUnit{}, err
		}
	}
	if parent := principal.Capability.Parent; parent != nil {
		p, err := s.authority.ResolveAuthority(ctx, *parent)
		if err != nil {
			return controllerwire.ClaimedUnit{}, err
		}
		unit.ParentCapabilityExpiry = p.Capability.ExpiresAt
	}
	if err := runners.ValidateAward(*unit, principal.Capability.Delivery); err != nil {
		return controllerwire.ClaimedUnit{}, err
	}
	return *unit, nil
}

func (s *EngineController) exchange(ctx context.Context, authorized capability.Authorized, compact bool) (controllerwire.ExchangeResponse, error) {
	if s.authority == nil {
		return controllerwire.ExchangeResponse{}, routepolicy.MissingEndpointPolicy()
	}
	ref := authorized.Principal.Authority
	if ref.Kind != capability.AuthorityCapability || ref.ID == "" || ref.ID != authorized.Principal.Capability.Prefix {
		return controllerwire.ExchangeResponse{}, invalidEngineBody("exchange requires bootstrap authority")
	}
	issued, err := s.authority.ExchangeCapability(ctx, capability.ExchangeSpec{BootstrapPrefix: ref.ID, CompactJob: compact})
	if err != nil {
		return controllerwire.ExchangeResponse{}, err
	}
	c := issued.Capability
	snapshot, err := s.authority.ReadAuthentication(ctx, capability.CredentialLookup{Class: capability.CredentialBearer, Digest: c.Digest, Audience: capability.Controller}, capability.RequestEvidence{})
	if err != nil {
		return controllerwire.ExchangeResponse{}, err
	}
	claim := store.UnitClaim{Team: store.Team(c.Team), Kind: c.Unit, RunID: c.Binding.RunID, NodeID: c.Binding.NodeID, Bearer: []byte(issued.Raw), Award: runstate.ClaimAward{CapabilityPrefix: c.Prefix, Holder: c.Binding.Holder, Generation: runspec.ClaimGeneration(c.Binding.Generation), LeaseExpiresAt: snapshot.Binding.LeaseExpiresAt}}
	if c.Unit == capability.UnitEval {
		if snapshot.Binding.Expansion == nil {
			return controllerwire.ExchangeResponse{}, invalidEngineBody("exchanged evaluation has no lease")
		}
		claim.SourceGeneration = c.Binding.Generation
		claim.Award.Generation = runspec.ClaimGeneration(snapshot.Binding.Expansion.Lease.Generation)
		claim.Award.LeaseExpiresAt = snapshot.Binding.Expansion.ExpiresAt
	}
	unit, err := s.claimedUnitProjected(ctx, claim, false, compact)
	if err != nil {
		return controllerwire.ExchangeResponse{}, err
	}
	return controllerwire.ExchangeResponse{Claim: unit}, nil
}
