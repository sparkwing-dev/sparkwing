package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
)

const schema46Digest = "f6fda0e94572855088d83073dac64448df85244b994a9d43e35eaf040b955e35"

type claimSpec struct {
	AwardCanSkipIdleGraph bool            `json:"award_can_skip_idle_graph,omitempty"`
	AwardEngine           json.RawMessage `json:"award_engine,omitempty"`
	AwardRequestHash      runspec.Hash    `json:"award_request_hash,omitempty"`
	Resolved              struct {
		Settings struct {
			Options     *runspec.Options      `json:"options"`
			Concurrency []runspec.Concurrency `json:"concurrency"`
		} `json:"settings"`
		Guards        runspec.Guards           `json:"guards"`
		DefaultBranch runspec.Optional[string] `json:"default_branch"`
	} `json:"resolved"`
}

func claimSpecFrom(spec *runspec.Spec) *claimSpec {
	if spec == nil {
		return nil
	}
	var out claimSpec
	out.Resolved.Settings.Options = &spec.Resolved.Settings.Options
	out.Resolved.Settings.Concurrency = spec.Resolved.Settings.Concurrency
	out.Resolved.Guards = spec.Resolved.Guards
	out.Resolved.DefaultBranch = spec.Resolved.DefaultBranch
	return &out
}

func (*Operator) backfillClaimSpecTx(ctx context.Context, tx *storeTx) error {
	const batchSize = 128
	type projection struct {
		team Team
		id   string
		body []byte
	}
	var cursor string
	for {
		rows, err := tx.queryContext(ctx, `SELECT team,id,spec_json FROM runs WHERE finished_at IS NULL AND spec_json IS NOT NULL AND id>? ORDER BY id LIMIT ?`, cursor, batchSize)
		if err != nil {
			return err
		}
		start := cursor
		batch := make([]projection, 0, batchSize)
		for rows.Next() {
			var item projection
			var raw []byte
			if err := rows.Scan(&item.team, &item.id, &raw); err != nil {
				return errors.Join(err, rows.Close())
			}
			cursor = item.id
			spec, err := decodeClaimSpec(raw)
			if err != nil || spec == nil {
				continue
			}
			item.body, err = json.Marshal(spec)
			if err != nil {
				return errors.Join(err, rows.Close())
			}
			batch = append(batch, item)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if cursor == start {
			return nil
		}
		for _, item := range batch {
			if _, err := tx.execContext(ctx, `UPDATE runs SET claim_spec_json=? WHERE team=? AND id=?`, item.body, item.team, item.id); err != nil {
				return err
			}
		}
	}
}

func decodeClaimSpec(raw []byte) (*claimSpec, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if !utf8.Valid(raw) {
		return nil, persistedRunError(errors.New("run spec is not valid UTF-8"))
	}
	var spec *claimSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, persistedRunError(err)
	}
	return spec, nil
}

func readClaimSpecTx(ctx context.Context, tx *storeTx, team Team, id string) (*claimSpec, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(claim_spec_json,spec_json) FROM runs WHERE team=? AND id=?`, team, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("run", id)
	}
	if err != nil {
		return nil, err
	}
	return decodeClaimSpec(raw)
}
