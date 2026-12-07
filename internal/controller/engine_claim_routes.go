package controller

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func (s *Server) claimEndpoints() []controllerwire.Endpoint {
	e := s.engineController
	return []controllerwire.Endpoint{
		{Method: "POST", Pattern: "/api/v1/runners/claim", Authentication: capability.AuthCapability, Decode: e.claimTarget, Handle: s.claimHandler(e)},
		{Method: "POST", Pattern: "/api/v1/launcher/claim", Authentication: capability.AuthCapability, Decode: e.claimTarget, Handle: s.claimHandler(e)},
		{Method: "POST", Pattern: "/api/v1/launcher/sync", Authentication: capability.AuthCapability, Decode: launcherSyncTarget, Handle: e.handleSyncLauncher},
		{Method: "POST", Pattern: "/api/v1/runs/{run}/claim", Authentication: capability.AuthCapability, Decode: e.claimTarget, ResolveTarget: e.resolveRunSelector, Handle: s.claimHandler(e)},
		{Method: "POST", Pattern: "/api/v1/claims/exchange", Authentication: capability.AuthCapability, Decode: authorityTarget, ResolveTarget: ownUnitTarget, Handle: s.exchangeHandler(e)},
		{Method: "POST", Pattern: "/api/v1/claims/{claim}/heartbeat", Authentication: capability.AuthCapability, Decode: claimIDTarget, ResolveTarget: ownUnitTarget, Handle: e.handleRenewal},
		{Method: "POST", Pattern: "/api/v1/runs/{run}/jobs/{job}/reconcile", Authentication: capability.AuthCapability, Decode: runSelectorTarget, ResolveTarget: e.resolveRunSelector, Handle: func(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
			ctx := s.placementContext(r.Context())
			return e.handleReconcile(w, r.WithContext(ctx), a)
		}},
	}
}

func launcherSyncTarget(*http.Request) (capability.RequestEvidence, error) {
	return capability.RequestEvidence{Target: capability.Target{ClaimKinds: []capability.UnitKind{capability.UnitPlan, capability.UnitEval, capability.UnitNode}}}, nil
}

func claimIDTarget(r *http.Request) (capability.RequestEvidence, error) {
	return capability.RequestEvidence{Target: capability.Target{ClaimID: r.PathValue("claim")}}, nil
}

func ownUnitTarget(_ context.Context, p capability.Principal, target capability.Target) (capability.Target, error) {
	c, b := p.Capability, p.Capability.Binding
	target.Team, target.RunID, target.NodeID = c.Team, b.RunID, b.NodeID
	target.Unit, target.UnitID, target.UnitGeneration, target.UnitHolder = c.Unit, c.UnitID, b.Generation, b.Holder
	if lease := b.Expansion; lease != nil {
		target.UnitGeneration, target.UnitHolder = lease.Generation, lease.Holder
		target.UnitSourceNodeID, target.UnitSourceGeneration = b.NodeID, b.Generation
	}
	return target, nil
}

func (s *EngineController) claimTarget(r *http.Request) (capability.RequestEvidence, error) {
	evidence, _ := runSelectorTarget(r)
	body, err := decodeClaimRequest(r)
	if err != nil {
		return evidence, err
	}
	evidence.Target = capability.Target{RunID: body.RunID, NodeID: body.JobID, ClaimKinds: slices.Clone(body.Kinds)}
	return evidence, nil
}

func decodeClaimRequest(r *http.Request) (controllerwire.ClaimRequest, error) {
	var body controllerwire.ClaimRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return body, err
	}
	body.CompactSource = r.Header.Get(controllerwire.ClaimSourceFormatHeader) == controllerwire.ClaimSourceFormatV1
	if raw := r.Header.Get(controllerwire.RunnerMaxConcurrentHeader); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			return body, invalidEngineBody("runner concurrency header must be positive")
		}
		body.MaxConcurrent = value
	}
	if raw := r.Header.Get(controllerwire.ClaimWaitHeader); raw != "" {
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || ms < 0 {
			return body, invalidEngineBody("claim wait header must be a nonnegative whole number of milliseconds")
		}
		body.Wait = time.Duration(min(ms, controllerwire.MaxClaimWait.Milliseconds())) * time.Millisecond
	}
	if run := r.PathValue("run"); run != "" {
		kind, job := capability.UnitTrigger, r.PathValue("job")
		if job != "" {
			kind = capability.UnitNode
		}
		if body.RunID != "" && body.RunID != run || body.JobID != "" && body.JobID != job || len(body.Kinds) != 1 || body.Kinds[0] != kind {
			return body, invalidEngineBody("named claim must select its path and unit kind")
		}
		body.RunID, body.JobID = run, job
	}
	if _, err := engineClaimTarget(body); err != nil {
		return body, err
	}
	return body, nil
}

func (s *Server) claimHandler(engine *EngineController) func(http.ResponseWriter, *http.Request, capability.Authorized) error {
	return func(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
		body, err := decodeClaimRequest(r)
		if err != nil {
			return err
		}
		key, ok := s.admitRunnerRequest(w, r, a, budgetClassClaim)
		if !ok {
			return nil
		}
		ctx := s.placementContext(r.Context())
		response, err := engine.Claim(ctx, a, body)
		team := store.Team(a.Principal.Capability.Team)
		if response.Claim != nil {
			// safety: a Cloud launcher holds no team, so its award counts for the awarded unit's team.
			if team == "" {
				team = store.Team(response.Claim.Request.Request.Team)
			}
			s.recordTeamQueueActivity(team, time.Now())
		} else {
			if limiter := s.requestBudget.limiter(budgetClassClaim); limiter != nil {
				limiter.Penalize(key, time.Now())
			}
			s.writeClaimPollAdvice(w, team)
			if response.Held {
				w.Header().Set(controllerwire.ClaimHeldHeader, "1")
			}
		}
		if err != nil {
			return engineLookupError(err)
		}
		if response.Claim == nil {
			if record, ok := r.Context().Value(auditCtxKey{}).(*auditRecord); ok {
				record.emptyPoll = true
			}
		}
		if !s.nodeSnapshotOmissionDisabled && response.Claim != nil && response.Claim.Delivery == capability.DeliveryDirect && response.Claim.Unit == capability.UnitNode && response.Claim.Accepted != nil && response.Claim.Accepted.AcceptedGeneration > 0 {
			w.Header().Set(localhostwire.AcceptedGenerationHeader, strconv.FormatInt(response.Claim.Accepted.AcceptedGeneration, 10))
		}
		writeJSON(w, http.StatusOK, response)
		return nil
	}
}

func (s *Server) exchangeHandler(engine *EngineController) func(http.ResponseWriter, *http.Request, capability.Authorized) error {
	return func(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
		var body struct{}
		if err := decodeEngineRequest(r, &body); err != nil {
			return err
		}
		response, err := engine.exchange(r.Context(), a, !s.nodeSnapshotOmissionDisabled && r.Header.Get(controllerwire.CompactExchangeHeader) == "v1")
		if err != nil {
			return engineLookupError(err)
		}
		if !s.nodeSnapshotOmissionDisabled && response.Claim.Delivery == capability.DeliveryDirect && response.Claim.Unit == capability.UnitNode && response.Claim.Accepted != nil && response.Claim.Accepted.AcceptedGeneration > 0 {
			w.Header().Set(localhostwire.AcceptedGenerationHeader, strconv.FormatInt(response.Claim.Accepted.AcceptedGeneration, 10))
		}
		writeJSON(w, http.StatusOK, response)
		return nil
	}
}

func (s *EngineController) handleReconcile(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body controllerwire.ReconcileRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	body.FenceOnly = r.Header.Get(controllerwire.ReconcileAwardRequestHeader) == controllerwire.ReconcileFenceFormat
	response, err := s.ReconcileJob(r.Context(), a, body)
	if err != nil {
		return engineLookupError(err)
	}
	if response.Fence != nil {
		w.Header().Set(controllerwire.ReconcileAwardResponseHeader, controllerwire.ReconcileFenceFormat)
	}
	writeJSON(w, http.StatusOK, response)
	return nil
}

func (s *EngineController) handleSyncLauncher(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body controllerwire.LauncherSyncRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	values := r.Header.Values(controllerwire.LauncherSyncResponseFormatHeader)
	body.CompactActivations = len(values) == 1 && values[0] == controllerwire.LauncherSyncActivationCompactV1
	response, err := s.SyncLauncher(r.Context(), a, body)
	if err != nil {
		return engineLookupError(err)
	}
	writeJSON(w, http.StatusOK, response)
	return nil
}

// ClaimPolicyRouter shares the HTTP claim inventory with embedded claimants.
func (s *EngineController) ClaimPolicyRouter() (*routepolicy.Router, error) {
	if s == nil {
		return nil, errors.New("store hosting requires the owned store and native services")
	}
	router := routepolicy.New(controllerAuthorization(s.authorization, s.ResolveTenant))

	server := &Server{engineController: s}
	for _, endpoint := range server.claimEndpoints() {
		if err := router.Register(endpoint); err != nil {
			return nil, err
		}
	}
	return router, router.Validate()
}
