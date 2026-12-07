package controller

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/store"
)

type runPageCursor struct {
	Scope    string `json:"scope"`
	Snapshot int64  `json:"snapshot"`
	Through  int64  `json:"through"`
}

func newRunPageCursor(team string, query controllerwire.RunQuery) (runPageCursor, error) {
	raw := query.Cursor
	query.Cursor = ""
	scope, err := selectionFingerprint(team, query)
	if err != nil {
		return runPageCursor{}, err
	}
	cursor := runPageCursor{Scope: scope, Snapshot: math.MaxInt64, Through: math.MaxInt64}
	if raw != "" {
		body, err := base64.RawURLEncoding.DecodeString(raw)
		var decoded runPageCursor
		if err != nil || json.Unmarshal(body, &decoded) != nil || decoded.Scope != cursor.Scope || decoded.Snapshot < 1 || decoded.Through < query.AfterNumber || decoded.Through >= decoded.Snapshot {
			return cursor, invalidEngineBody("run cursor does not match this selection")
		}
		cursor = decoded
	}
	return cursor, nil
}

func (s *Server) handleRunPage(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	query, err := parseRunSelection(r)
	if err != nil {
		return err
	}
	if views, ok := r.URL.Query()["view"]; ok {
		if len(views) != 1 || views[0] != controllerwire.RunViewSummary {
			return invalidEngineBody("view must be summary or absent")
		}
		query.View = views[0]
	}
	tenant, err := s.reportingTenant(r, a)
	if err != nil {
		return engineLookupError(err)
	}
	cursor, err := newRunPageCursor(a.Target.Team, query)
	if err != nil {
		return err
	}
	page, err := s.readRunPage(r.Context(), tenant, a, query, &cursor)
	if err != nil {
		return engineLookupError(err)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (s *Server) readRunPage(ctx context.Context, tenant *store.Tenant, a capability.Authorized, query controllerwire.RunQuery, cursor *runPageCursor) (controllerwire.RunPage, error) {
	q := runPageQuery(query, cursor.Through)
	if query.View == controllerwire.RunViewSummary && !query.MatchesFailureText() {
		result, err := tenant.ListRunSummaries(ctx, a, q, func(run store.RunListEntry) bool { return runListEntryMatches(run, query) })
		if err != nil {
			return controllerwire.RunPage{}, err
		}
		page := controllerwire.RunPage{View: controllerwire.RunViewSummary, Runs: make([]controllerwire.RunDetail, 0, len(result.Views))}
		for _, row := range result.Views {
			page.Runs = append(page.Runs, controllerwire.RunDetail{
				ID: row.ID, Number: row.Number, Status: row.Status, Team: a.Target.Team, StateSeq: row.StateSeq,
				StartedAt: row.StartedAt, FinishedAt: row.FinishedAt, CancelRequestedAt: row.CancelRequestedAt,
				Inputs: runspec.Display{Pipeline: row.InputPipeline, Git: row.Git, Agent: row.Agent, Lineage: row.Lineage},
			})
		}
		return cursor.finish(page, result.Newest, result.More)
	}
	result, err := tenant.ListRunPage(ctx, a, q, func(view store.RunView) bool { return runSelectionMatches(view, query) })
	if err != nil {
		return controllerwire.RunPage{}, err
	}
	page := controllerwire.RunPage{Runs: make([]controllerwire.RunDetail, 0, len(result.Views))}
	for _, view := range result.Views {
		target := a.Target
		target.RunID = view.Snapshot.Run.ID
		facts, err := s.engineController.runViewStatus(ctx, view)
		if err != nil {
			return controllerwire.RunPage{}, err
		}
		detail, err := runDetailResponse(target, facts)
		if err != nil {
			return controllerwire.RunPage{}, err
		}
		page.Runs = append(page.Runs, detail)
	}
	return cursor.finish(page, result.Newest, result.More)
}

func (cursor *runPageCursor) finish(page controllerwire.RunPage, newest int64, more bool) (controllerwire.RunPage, error) {
	if !more {
		return page, nil
	}
	// safety: pin the newest run in range even when it did not match, so later pages exclude new arrivals.
	if cursor.Snapshot == math.MaxInt64 {
		cursor.Snapshot = newest
	}
	cursor.Through = page.Runs[len(page.Runs)-1].Number - 1
	body, err := json.Marshal(cursor)
	if err != nil {
		return controllerwire.RunPage{}, err
	}
	page.NextCursor, page.Truncated = base64.RawURLEncoding.EncodeToString(body), true
	return page, nil
}

func runPageQuery(q controllerwire.RunQuery, through int64) store.RunPageQuery {
	out := store.RunPageQuery{
		After: q.AfterNumber, Through: through, Limit: q.Limit, ParentRunID: q.ParentRunID, RootOnly: q.ParentRunID == "" && q.RootOnly,
		StartedAfter: q.StartedAfter, StartedBefore: q.StartedBefore, FinishedAfter: q.FinishedAfter, FinishedBefore: q.FinishedBefore,
	}
	out.Pipelines, out.ExcludePipelines = splitSelection([]string{q.Pipeline})
	out.Statuses, out.ExcludeStatuses = splitSelection([]string{q.Status})
	out.Branches, out.ExcludeBranches = splitSelection(q.Branches)
	out.SHAPrefixes, _ = splitSelection([]string{q.SHA})
	out.Repos, out.ExcludeRepos = splitSelection(q.Repos)
	return out
}

// safety: mirrors selectionValues, a leading "!" excluding and an empty expression selecting nothing,
// so the store query keeps every run the Go filter keeps.
func splitSelection(expressions []string) (include, exclude []string) {
	for _, expression := range expressions {
		if expression == "" {
			continue
		}
		if value, negated := strings.CutPrefix(expression, "!"); negated {
			exclude = append(exclude, value)
		} else {
			include = append(include, expression)
		}
	}
	return include, exclude
}
