package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

// RunListEntry holds the fields used to select and print one run in a summary page.
type RunListEntry struct {
	ID, Pipeline, Status                     string
	Number, StateSeq                         int64
	StartedAt, FinishedAt, CancelRequestedAt *time.Time
	Git                                      runspec.Git
	Agent                                    string
	Lineage                                  runspec.Lineage
	InputPipeline                            string
}

func (r RunListEntry) runNumber() int64 { return r.Number }

// ListRunSummaries uses the same authority, cursor and lookahead as ListRunPage.
func (t *Tenant) ListRunSummaries(ctx context.Context, a capability.Authorized, q RunPageQuery, match func(RunListEntry) bool) (runPage[RunListEntry], error) {
	return listRunPage(ctx, t, a, q, match, readRunSummariesBatch)
}

func readRunSummariesBatch(ctx context.Context, tx *storeTx, team Team, q RunPageQuery, where string, args []any) (_ []RunListEntry, err error) {
	const columns = "id,number,pipeline,status,started_at,finished_at,cancel_requested_at,state_seq,request_json,lineage_json"
	rows, err := tx.queryContext(ctx, runPageQuerySQL(tx.dialect, q, where, columns), args...)
	if err != nil {
		return nil, err
	}
	defer closeRowsInto(rows, &err)
	var entries []RunListEntry
	for rows.Next() {
		var entry RunListEntry
		var start, finish, cancel sql.NullInt64
		var request, lineage []byte
		if err := rows.Scan(&entry.ID, &entry.Number, &entry.Pipeline, &entry.Status, &start, &finish, &cancel, &entry.StateSeq, &request, &lineage); err != nil {
			return nil, err
		}
		// safety: listing does not open sealed arguments. Only request fields used by listing can enter the response.
		var seal struct {
			RunID   string `json:"run_id"`
			Request struct {
				Team     string `json:"team"`
				Pipeline string `json:"pipeline"`
				Agent    string `json:"agent"`
				Git      struct {
					Ref        string             `json:"ref"`
					SHA        string             `json:"sha"`
					Repository runspec.Repository `json:"repository"`
				} `json:"git"`
			} `json:"request"`
		}
		if err := json.Unmarshal(request, &seal); err != nil {
			return nil, persistedRunError(err)
		}
		if len(lineage) > 0 {
			if err := json.Unmarshal(lineage, &entry.Lineage); err != nil {
				return nil, persistedRunError(err)
			}
		}
		if seal.Request.Team != string(team) || seal.RunID == "" || seal.RunID != entry.ID && entry.Lineage.RetryOf == "" {
			return nil, persistedRunError(errors.New("invalid run identity in listing"))
		}
		entry.InputPipeline, entry.Agent = seal.Request.Pipeline, seal.Request.Agent
		git := seal.Request.Git
		entry.Git = runspec.Git{Ref: git.Ref, SHA: git.SHA, Repository: git.Repository.ForDisplay()}
		entry.StartedAt, entry.FinishedAt, entry.CancelRequestedAt = stateTime(start), stateTime(finish), stateTime(cancel)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
