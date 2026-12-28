package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// LiveRunIDs returns the requested runs that can still admit work for this tenant.
func (t *Tenant) LiveRunIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	live := make(map[string]bool, len(ids))
	for batch := range slices.Chunk(ids, 128) {
		if err := t.collectLiveRunIDs(ctx, batch, live); err != nil {
			return nil, err
		}
	}
	return live, nil
}

func (t *Tenant) collectLiveRunIDs(ctx context.Context, ids []string, live map[string]bool) (err error) {
	args := make([]any, 1, len(ids)+1)
	args[0] = t.team
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := t.s.query(ctx, `SELECT id FROM runs WHERE team=? AND finished_at IS NULL
 AND cancel_requested_at IS NULL AND id IN (`+strings.Repeat("?,", len(ids)-1)+`?)`, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		live[id] = true
	}
	return rows.Err()
}

// TerminalRunIDs returns the requested runs that cannot admit work. A true value records a cancellation request.
func (t *Tenant) TerminalRunIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	terminal := make(map[string]bool)
	for batch := range slices.Chunk(ids, 128) {
		args := make([]any, 1, len(batch)+1)
		args[0] = t.team
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := t.s.query(ctx, `SELECT id, cancel_requested_at IS NOT NULL FROM runs WHERE team=? AND (finished_at IS NOT NULL OR cancel_requested_at IS NOT NULL)
 AND id IN (`+strings.Repeat("?,", len(batch)-1)+`?)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var cancelled bool
			if err := rows.Scan(&id, &cancelled); err != nil {
				return nil, errors.Join(err, rows.Close())
			}
			terminal[id] = cancelled
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	return terminal, nil
}

// RunsFinishedBefore returns the requested runs that finished before cutoff.
func (t *Tenant) RunsFinishedBefore(ctx context.Context, ids []string, cutoff time.Time) ([]string, error) {
	var finished []string
	for batch := range slices.Chunk(ids, 128) {
		args := make([]any, 2, len(batch)+2)
		args[0], args[1] = t.team, cutoff.UnixNano()
		for _, id := range batch {
			args = append(args, id)
		}
		rows, err := t.s.query(ctx, `SELECT id FROM runs WHERE team=? AND finished_at < ? AND id IN (`+strings.Repeat("?,", len(batch)-1)+`?)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, errors.Join(err, rows.Close())
			}
			finished = append(finished, id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}
	return finished, nil
}

// LocalCheckoutsInUseSince returns the local checkouts that supply the source of runs still unfinished at since.
func (t *Tenant) LocalCheckoutsInUseSince(ctx context.Context, since time.Time) (_ []string, err error) {
	rows, err := t.s.query(ctx, `SELECT id, request_json FROM runs WHERE team=? AND (finished_at IS NULL OR finished_at >= ?)`, t.team, since.UnixNano())
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	var checkouts []string
	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		var accepted struct {
			Request struct {
				Source struct {
					Location struct {
						LocalCheckout string `json:"local_checkout"`
					} `json:"location"`
				} `json:"source"`
			} `json:"request"`
		}
		if err := json.Unmarshal(body, &accepted); err != nil {
			return nil, fmt.Errorf("read the request of run %s: %w", id, err)
		}
		if checkout := accepted.Request.Source.Location.LocalCheckout; checkout != "" {
			checkouts = append(checkouts, checkout)
		}
	}
	return checkouts, rows.Err()
}
