package controller

import (
	"context"
	"net/http"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/capacity"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// sizingReader supplies tenant-scoped sizing without exposing another persistence owner.
type sizingReader interface {
	GetPipelineProfile(context.Context, string, string) (*store.PipelineProfile, error)
}

func (s *Server) sizingReader(ctx context.Context, team string) (sizingReader, error) {
	return tenantPort[sizingReader](ctx, s, store.Team(team))
}

func (s *Server) sizingEndpoints() []controllerwire.Endpoint {
	return []controllerwire.Endpoint{
		{Method: "GET", Pattern: "/api/v1/pipelines/{name}/sizing", Authentication: capability.AuthCapability, Decode: sizingTarget, Handle: s.handleGetPipelineProfile},
		{Method: "GET", Pattern: "/api/v1/sizing", Authentication: capability.AuthCapability, Decode: authorityTarget, Handle: s.handleListSizing},
		{Method: "GET", Pattern: "/api/v1/sizing/explain", Authentication: capability.AuthCapability, Decode: authorityTarget, Handle: s.handleExplainSizing},
	}
}

// safety: charges resolve against this host's cores and only a machine's own jobs are
// measured, so any other controller would report figures that mean nothing.
func (s *Server) localSizing(r *http.Request, a capability.Authorized) (*store.Tenant, error) {
	if s.dashboard == nil || !s.dashboard.Local {
		return nil, &apierr.Error{Code: hosterr.CapabilityUnsupported, Message: "learned sizing belongs to a machine's local controller; this controller keeps none"}
	}
	tenant, err := s.reportingTenant(r, a)
	if err != nil {
		return nil, engineLookupError(err)
	}
	return tenant, nil
}

func (s *Server) handleListSizing(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	tenant, err := s.localSizing(r, a)
	if err != nil {
		return err
	}
	rows, err := tenant.ListPipelineProfiles(r.Context(), r.URL.Query().Get("pipeline"))
	if err != nil {
		return engineLookupError(err)
	}
	sizing, page, err := pageCollection(r, a, capacity.Sizing(rows, s.machineCores), func(row controllerwire.SizingDetail) string { return row.Pipeline })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, controllerwire.SizingPage{
		MachineCores: s.machineCores, Constants: capacity.SizingConstants(s.machineCores),
		Sizing: sizing, NextCursor: page.NextCursor, Truncated: page.Truncated,
	})
	return nil
}

func (s *Server) handleExplainSizing(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	tenant, err := s.localSizing(r, a)
	if err != nil {
		return err
	}
	pipeline := r.URL.Query().Get("pipeline")
	if pipeline == "" {
		return invalidEngineBody("pipeline is required")
	}
	rows, err := tenant.ListPipelineProfiles(r.Context(), pipeline)
	if err != nil {
		return engineLookupError(err)
	}
	if len(rows) == 0 {
		return &apierr.Error{Code: apierr.NotFound, Message: "sizing record not found"}
	}
	samples, err := tenant.ProfileSamples(r.Context(), pipeline, "")
	if err != nil {
		return engineLookupError(err)
	}
	writeJSON(w, http.StatusOK, capacity.Explain(rows, samples, s.machineCores))
	return nil
}

func sizingTarget(r *http.Request) (capability.RequestEvidence, error) {
	return capability.RequestEvidence{Target: capability.Target{Pipeline: r.PathValue("name"), NodeID: r.URL.Query().Get("job")}}, nil
}

var _ sizingReader = (*store.Tenant)(nil)
