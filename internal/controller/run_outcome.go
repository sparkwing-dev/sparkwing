package controller

import (
	"net/http"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

func (s *Server) handleRunObservation(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	if a.Principal.Class != capability.CredentialPeer || r.URL.Query().Get("projection") != "outcome" {
		return s.engineController.handleRunDetail(w, r, a)
	}
	ctx := r.Context()
	team, run := store.Team(a.Target.Team), a.Target.RunID
	tenant, err := s.tenantForTeam(ctx, team)
	if err != nil {
		return engineLookupError(err)
	}
	after, wait := snapshotCondition(r)
	var stop <-chan struct{}
	// safety: this hold has no expiry wake, so credentials with a deadline get an immediate read.
	if wait > 0 && s.runWake != nil && a.Principal.Capability.ExpiresAt == nil {
		shutdown, release, ok := s.snapshotHolds.admit(team)
		if ok {
			defer release()
			if extendResponseDeadlines(w, wait) {
				stop = shutdown
			}
		}
	}
	until := time.Now().Add(wait)
	for {
		var watch store.RunWatch
		if stop != nil {
			watch = s.runWake.WatchRun(team, run)
			if err := tenant.Reauthorize(ctx, a, r.Method, "/api/v1/runs/{run}"); err != nil {
				watch.Release()
				return engineLookupError(err)
			}
		}
		read := time.Now()
		row, err := tenant.ReadRun(ctx, run)
		if err != nil {
			watch.Release()
			return engineLookupError(err)
		}
		version := string(row.State)
		if stop == nil || version != after || !read.Before(until) || row.FinishedAt != nil {
			watch.Release()
			w.Header().Set("ETag", `W/"`+version+`"`)
			if version == after {
				w.WriteHeader(http.StatusNotModified)
				return nil
			}
			writeJSON(w, http.StatusOK, controllerwire.RunOutcome{ID: row.ID, Status: version})
			return nil
		}

		_, err = awaitSnapshotWake(ctx, watch.Run, watch.Authority, nil, stop, read, until)
		watch.Release()
		if err != nil {
			return err
		}
	}
}
