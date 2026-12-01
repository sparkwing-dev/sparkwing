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
	result, err := tenant.ListRunPage(ctx, a, runPageQuery(query, cursor.Through), func(view store.RunView) bool { return runSelectionMatches(view, query) })
	if err != nil {
		return controllerwire.RunPage{}, err
	}
	// safety: the cursor pins the newest run in range, matching or not, so later pages exclude runs admitted after
	// the first page.
	if cursor.Snapshot == math.MaxInt64 && result.Newest > 0 {
		cursor.Snapshot = result.Newest
	}
	page := controllerwire.RunPage{Runs: make([]controllerwire.RunDetail, 0, len(result.Views))}
	for _, view := range result.Views {
		run := view.Snapshot.Run
		target := a.Target
		target.RunID = run.ID
		facts, err := s.engineController.runViewStatus(ctx, view)
		if err != nil {
			return controllerwire.RunPage{}, err
		}
		detail, err := runDetailResponse(target, facts)
		if err != nil {
			return controllerwire.RunPage{}, err
		}
		page.Runs = append(page.Runs, detail)
		cursor.Through = run.Number - 1
	}
	if result.More {
		body, err := json.Marshal(cursor)
		if err != nil {
			return controllerwire.RunPage{}, err
		}
		page.NextCursor, page.Truncated = base64.RawURLEncoding.EncodeToString(body), true
	}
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
