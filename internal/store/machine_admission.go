package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

// LoadMachineAdmission reads the controller's complete machine-admission state.
// A store without a saved state returns nil and no error.
func (s *Store) LoadMachineAdmission(ctx context.Context) ([]byte, error) {
	var state []byte
	err := s.queryRow(ctx, `SELECT state_json FROM local_machine_admission WHERE singleton=1`).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load machine admission: %w", err)
	}
	return state, nil
}

// SaveMachineAdmission atomically replaces the controller's complete JSON state,
// including the ledger and request receipts that identify retries.
func (s *Store) SaveMachineAdmission(ctx context.Context, state []byte) error {
	return s.SaveMachineAdmissionWithArrivals(ctx, state, nil)
}

// MachineRunArrival looks up the first capacity request the machine committed for this run.
func (s *Store) MachineRunArrival(ctx context.Context, runID string) (uint64, error) {
	var first uint64
	err := s.queryRow(ctx, `SELECT first_request FROM local_machine_run_arrivals WHERE run_id=?`, runID).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return first, err
}

// SaveMachineAdmissionWithArrivals commits new run ranks with their first tickets.
func (s *Store) SaveMachineAdmissionWithArrivals(ctx context.Context, state []byte, arrivals map[string]uint64) error {
	if !json.Valid(state) {
		return errors.New("save machine admission: invalid JSON state")
	}
	err := s.inTx(ctx, func(tx *storeTx) error {
		for run, first := range arrivals {
			var local any
			if !wingwire.RunID(run).Remote() {
				local = run
			}
			if _, err := tx.execContext(ctx, `INSERT INTO local_machine_run_arrivals(run_id,first_request,local_run_id)
VALUES(?,?,(SELECT id FROM runs WHERE team=? AND id=?))`, run, first, DefaultTeam, local); err != nil {
				return err
			}
		}
		_, err := tx.execContext(ctx, `INSERT INTO local_machine_admission(singleton,state_json) VALUES (1,?)
ON CONFLICT(singleton) DO UPDATE SET state_json=excluded.state_json`, state)
		return err
	})
	if err != nil {
		return fmt.Errorf("save machine admission: %w", err)
	}
	return nil
}
