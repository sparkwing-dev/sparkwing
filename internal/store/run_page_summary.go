package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// RunListEntry holds the fields used to select and print one run in a summary page.
type RunListEntry struct {
	ID, Pipeline, Status                     string
	Number, StateSeq                         int64
	StartedAt, FinishedAt, CancelRequestedAt *time.Time
	Git                                      runspec.ListGit
	Agent                                    string
	Lineage                                  runspec.Lineage
	InputPipeline                            string
}

func (r RunListEntry) runNumber() int64 { return r.Number }

// ListRunSummaries uses the same authority, cursor and lookahead as ListRunPage.
func (t *Tenant) ListRunSummaries(ctx context.Context, a capability.Authorized, q RunPageQuery, match func(RunListEntry) bool) (runPage[RunListEntry], error) {
	q.Pipelines = distinctRunSelectors(q.Pipelines)
	q.Branches = distinctRunSelectors(q.Branches)
	return listRunPage(ctx, t, a, q, match, readRunSummariesBatch)
}

func readRunSummariesBatch(ctx context.Context, tx *storeTx, team Team, q RunPageQuery, where string, args []any, visit func(RunListEntry)) (err error) {
	query, bindings := runSummaryPageStatement(tx.dialect, team, q, where, args)
	rows, err := tx.queryContext(ctx, query, bindings...)
	if err != nil {
		return err
	}
	defer closeRowsInto(rows, &err)
	for rows.Next() {
		var entry RunListEntry
		var start, finish, cancel sql.NullInt64
		var raw []byte
		if err := rows.Scan(&entry.ID, &entry.Number, &entry.Pipeline, &entry.Status, &start, &finish, &cancel, &entry.StateSeq, &raw); err != nil {
			return err
		}
		var inputs runspec.ListInputs
		if err := json.Unmarshal(raw, &inputs); err != nil {
			return persistedRunError(err)
		}
		if inputs.Request.Team != string(team) || inputs.RunID == "" || inputs.RunID != entry.ID && inputs.Lineage.RetryOf == "" {
			return persistedRunError(errors.New("invalid run identity in listing"))
		}
		entry.InputPipeline, entry.Agent, entry.Lineage = inputs.Request.Pipeline, inputs.Request.Agent, inputs.Lineage
		entry.Git = inputs.Request.Git
		entry.StartedAt, entry.FinishedAt, entry.CancelRequestedAt = stateTime(start), stateTime(finish), stateTime(cancel)
		visit(entry)
	}
	return rows.Err()
}

func distinctRunSelectors(values []string) []string {
	if len(values) < 2 || len(values) > runPageMaxPushedValues {
		return values
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

const runListEntryColumns = "id,number,pipeline,status,started_at,finished_at,cancel_requested_at,state_seq,list_inputs_json"

func runSummaryPageStatement(dialect Dialect, team Team, q RunPageQuery, where string, values []any) (string, []any) {
	if dialect != DialectSQLite {
		return runPageQuerySQL(dialect, q, where, runListEntryColumns), append(append([]any{team, q.After, q.Through}, values...), q.Limit)
	}
	const order = " ORDER BY number DESC LIMIT ?"
	pipelines, branches := max(1, len(q.Pipelines)), max(1, len(q.Branches))
	// perf: SQLite merges equality ranges in number order. One range per distinct pair
	// keeps repeated selectors from duplicating runs and avoids sorting the matching history.
	// perf: preparing many ranges or repeating long filter lists can cost more than
	// scanning the covering index once.
	const maxTerms, maxVariables = 16, 1024
	terms := pipelines * branches
	paramsPerTerm := 4 + len(values) - (pipelines - 1) - (branches - 1)
	if terms == 1 || terms > maxTerms || terms*paramsPerTerm+1 > maxVariables {
		args := append([]any{team, team, q.After, q.Through}, values...)
		return sqliteRunSummarySelect(q, where) + order, append(args, q.Limit)
	}
	parts := make([]string, 0, terms)
	var args []any
	for i := range pipelines {
		arm := q
		if len(q.Pipelines) > 0 {
			arm.Pipelines = q.Pipelines[i : i+1]
		}
		for j := range branches {
			if len(q.Branches) > 0 {
				arm.Branches = q.Branches[j : j+1]
			}
			filter, bindings := runPageWhere(dialect, arm)
			parts = append(parts, sqliteRunSummarySelect(arm, filter))
			args = append(args, team, team, q.After, q.Through)
			args = append(args, bindings...)
		}
	}
	return strings.Join(parts, " UNION ALL ") + order, append(args, q.Limit)
}

func sqliteRunSummarySelect(q RunPageQuery, where string) string {
	const start = "SELECT " + runListEntryColumns + " FROM (SELECT "
	const fields = `,inputs.id,inputs.git_sha,inputs.repo_key,inputs.repo_display,inputs.parent_run_id,inputs.list_inputs_json,
		times.status,times.started_at,times.finished_at,state.cancel_requested_at,state.state_seq `
	const inputs = "runs AS inputs INDEXED BY idx_runs_list_inputs"
	const selectedInputs = " CROSS JOIN " + inputs + " ON inputs.team=selected.team AND inputs.number=selected.number"
	const state = `
		CROSS JOIN runs AS times INDEXED BY idx_runs_list_filter ON times.team=inputs.team AND times.number=inputs.number
		CROSS JOIN runs AS state INDEXED BY idx_runs_owner_snapshot_version ON state.team=inputs.team AND state.id=inputs.id
		WHERE inputs.team=? AND NOT EXISTS (SELECT 1 FROM run_retirements m WHERE m.team=? AND m.run_id=inputs.id)`
	const bounds = ") AS listed WHERE number>? AND number<=?"
	// perf: each selector index returns matching run numbers in page order. The three
	// covering indexes supply their displayed fields without traversing run overflow pages.
	page := start + "inputs.number,inputs.pipeline,inputs.git_branch" + fields + "FROM " + inputs + state
	switch {
	case len(q.Pipelines) == 1 && len(q.Branches) == 1:
		page = start + "selected.number,selected.pipeline,selected.git_branch" + fields +
			"FROM runs AS selected INDEXED BY idx_runs_list_pipeline_branch_number" + selectedInputs + state
	case len(q.Pipelines) == 1:
		page = start + "selected.number,selected.pipeline,inputs.git_branch" + fields +
			"FROM runs AS selected INDEXED BY idx_runs_list_pipeline_number" + selectedInputs + state
	case len(q.Branches) == 1:
		page = start + "selected.number,inputs.pipeline,selected.git_branch" + fields +
			"FROM runs AS selected INDEXED BY idx_runs_list_branch_number" + selectedInputs + state
	}
	return page + bounds + where
}
