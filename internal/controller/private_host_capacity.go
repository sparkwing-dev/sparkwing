package controller

import (
	"context"
	"net/http"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func (s *Server) localHostCapacity(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body localhostwire.LocalCapacityRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	if body.Binding.RunID != a.Target.RunID {
		return localHostRefusal()
	}
	tenant, err := s.tenantForTeam(r.Context(), store.Team(a.Target.Team))
	if err != nil {
		return err
	}
	result, err := tenant.MayStart(r.Context(), body.Binding, engineActor(a))
	if err != nil {
		return engineLookupError(err)
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Server) localHostJobHistory(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	result := localhostwire.LocalJobHistory{Jobs: map[string]runstate.JobHistory{}}
	// safety: only the machine's own controller holds the history of the machine a run's jobs are about to share.
	if _, local := localhostwire.LocalSocketPeer(r.Context()); local {
		tenant, err := s.tenantForTeam(r.Context(), store.Team(a.Target.Team))
		if err != nil {
			return err
		}
		// perf: the run host waits 500 ms for this answer; stopping the read at 200 ms frees the reader before then.
		ctx, cancel := context.WithTimeout(r.Context(), 200*time.Millisecond)
		defer cancel()
		history, err := tenant.RecentLocalJobHistory(ctx, a.Target.RunID)
		if err != nil {
			return engineLookupError(err)
		}
		result.Jobs = history
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

func (s *Server) localHostRelinquishStart(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body localhostwire.LocalCapacityRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	if body.Binding.RunID != a.Target.RunID {
		return localHostRefusal()
	}
	tenant, err := s.tenantForTeam(r.Context(), store.Team(a.Target.Team))
	if err != nil {
		return err
	}
	if err := tenant.RelinquishStart(r.Context(), body.Binding, engineActor(a)); err != nil {
		return engineLookupError(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) localHostReleaseEvaluation(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body localhostwire.LocalEvaluationRelease
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	tenant, err := s.tenantForTeam(r.Context(), store.Team(a.Target.Team))
	if err != nil {
		return err
	}
	result, err := tenant.ReleaseEvaluation(r.Context(), runspec.NodeRef{RunID: runspec.RunID(a.Target.RunID), NodeID: runspec.NodeID(body.NodeID)}, engineActor(a))
	if err != nil {
		return engineLookupError(err)
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}
