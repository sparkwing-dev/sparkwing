package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

var runListIndexes = []string{
	`CREATE INDEX idx_runs_list_inputs ON runs(team,number,id,pipeline,git_branch,git_sha,repo_key,repo_display,parent_run_id,list_inputs_json)`,
	`CREATE INDEX idx_runs_list_pipeline_number ON runs(team,pipeline,number)`,
	`CREATE INDEX idx_runs_list_branch_number ON runs(team,git_branch,number)`,
	`CREATE INDEX idx_runs_list_pipeline_branch_number ON runs(team,pipeline,git_branch,number)`,
}

func backfillRunListInputs(ctx context.Context, tx *storeTx) error {
	inputType := "BLOB"
	if tx.dialect == DialectPostgres {
		inputType = "BYTEA"
	}
	value := "(?,CAST(? AS " + inputType + "))"
	var afterTeam, afterID string
	for {
		rows, err := tx.queryContext(ctx, `SELECT team,id,request_json,lineage_json FROM runs WHERE (team,id)>(?,?) ORDER BY team,id LIMIT 128`, afterTeam, afterID)
		if err != nil {
			return err
		}
		previousTeam, previousID := afterTeam, afterID
		byTeam := make(map[string][]any)
		for rows.Next() {
			var team, id string
			var request, lineage []byte
			if err := rows.Scan(&team, &id, &request, &lineage); err != nil {
				return errors.Join(err, rows.Close())
			}
			afterTeam, afterID = team, id
			// safety: a corrupt document stays unreadable on its own summary page. It cannot block other runs from upgrading.
			inputs, err := runspec.PersistedListInputs(request, lineage)
			if err != nil {
				continue
			}
			raw, err := json.Marshal(inputs)
			if err != nil {
				return errors.Join(err, rows.Close())
			}
			byTeam[team] = append(byTeam[team], id, raw)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if afterTeam == previousTeam && afterID == previousID {
			break
		}
		for team, args := range byTeam {
			values := strings.Repeat(value+",", len(args)/2-1) + value
			_, err := tx.execContext(ctx, `WITH listed(id,inputs) AS (VALUES `+values+`)
				UPDATE runs SET list_inputs_json=listed.inputs FROM listed
				WHERE runs.team=? AND runs.id=listed.id`, append(args, team)...)
			if err != nil {
				return err
			}
		}
	}
	if tx.dialect == DialectSQLite {
		for _, index := range runListIndexes {
			if _, err := tx.execContext(ctx, index); err != nil {
				return err
			}
		}
	}
	return nil
}
