package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

const runListInputsIndex = `CREATE INDEX idx_runs_list_inputs ON runs(team,number,id,pipeline,git_branch,git_sha,repo_key,repo_display,parent_run_id,list_inputs_json)`

func backfillRunListInputs(ctx context.Context, tx *storeTx) error {
	type row struct {
		team, id string
		inputs   []byte
	}
	var after string
	for {
		rows, err := tx.queryContext(ctx, `SELECT team,id,request_json,lineage_json FROM runs WHERE id>? ORDER BY id LIMIT 128`, after)
		if err != nil {
			return err
		}
		start := after
		var batch []row
		for rows.Next() {
			var item row
			var request, lineage []byte
			if err := rows.Scan(&item.team, &item.id, &request, &lineage); err != nil {
				return errors.Join(err, rows.Close())
			}
			after = item.id
			// safety: a corrupt document stays unreadable on its own summary page. It cannot block other runs from upgrading.
			inputs, err := runspec.PersistedListInputs(request, lineage)
			if err != nil {
				continue
			}
			item.inputs, err = json.Marshal(inputs)
			if err != nil {
				return errors.Join(err, rows.Close())
			}
			batch = append(batch, item)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if after == start {
			break
		}
		for _, item := range batch {
			if _, err := tx.execContext(ctx, `UPDATE runs SET list_inputs_json=? WHERE team=? AND id=?`, item.inputs, item.team, item.id); err != nil {
				return err
			}
		}
	}
	if tx.dialect == DialectSQLite {
		_, err := tx.execContext(ctx, runListInputsIndex)
		return err
	}
	return nil
}
