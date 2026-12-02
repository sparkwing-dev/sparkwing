package store

import (
	"context"
	"encoding/json"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// Display projects accepted classifications without changing the immutable seal.
func (r RunRow) Display() runspec.Display {
	if r.argumentsUnavailable {
		display := r.display()
		for _, args := range []map[string]string{display.RequestedArgs, display.Args} {
			for name := range args {
				args[name] = unavailableArgumentValue
			}
		}
		display.Reproducer = nil
		return display
	}
	return r.display()
}

func (r RunRow) display() runspec.Display {
	if r.Spec == nil {
		return runspec.DisplayRequest(r.Request)
	}
	spec := *r.Spec
	spec.Resolved.SecretRegistration.Defaults = append([]runspec.SecretValue(nil), spec.Resolved.SecretRegistration.Defaults...)
	for _, expansion := range r.expansions {
		spec.Resolved.SecretRegistration.Defaults = append(spec.Resolved.SecretRegistration.Defaults, expansion.Registration.Defaults...)
	}
	return runspec.DisplaySpec(spec)
}

const unavailableArgumentValue = "(unavailable)"

func applyRunPresentation(run *Run, row RunRow) {
	display := row.Display()
	run.TrustClass = display.TrustClass
	run.Args = display.RequestedArgs
	if row.Spec != nil {
		run.Args = display.Args
	}
	run.Invocation = map[string]any{InvocationSecretArgsKey: display.SecretArgs}
}

type runPresentationSpec runspec.Spec

// perf: the presentation needs argument slots and display fields, while execution settings can hold one
// declaration per job. Shadow those fields so encoding/json validates their syntax without decoding them.
func (s *runPresentationSpec) UnmarshalJSON(body []byte) error {
	type spec runPresentationSpec
	type resolved runspec.Resolved
	projected := struct {
		*spec
		Declarations struct{} `json:"declarations"`
		Resolved     struct {
			*resolved
			Settings struct{} `json:"settings"`
		} `json:"resolved"`
	}{spec: (*spec)(s)}
	projected.Resolved.resolved = (*resolved)(&s.Resolved)
	return json.Unmarshal(body, &projected)
}

func presentationSpecArgumentSlots(s *runPresentationSpec) argumentSlots {
	return specArgumentSlots((*runspec.Spec)(s))
}

// safety: a list isolates unreadable sealed arguments to the affected run.
func (s *Store) decodeListedRun(run *Run, request, spec []byte) (RunRow, error) {
	var row RunRow
	if err := decodeRunRequest(s, run.team, run.ID, request, &row.Request); err != nil {
		if !runArgumentsUnreadable(err) {
			return RunRow{}, persistedRunError(err)
		}
		row.argumentsUnavailable = true
	}
	if len(spec) > 0 && string(spec) != "null" {
		row.Spec = new(runspec.Spec)
		if err := decodeRunDocument(s, run.team, run.ID, specArgumentsScope, spec, (*runPresentationSpec)(row.Spec), presentationSpecArgumentSlots); err != nil {
			if !runArgumentsUnreadable(err) {
				return RunRow{}, persistedRunError(err)
			}
			row.argumentsUnavailable = true
		}
	}
	return row, nil
}

func refreshListedRunTx(ctx context.Context, tx *storeTx, run *Run, row RunRow) error {
	expansions, unavailable, err := readAcceptedExpansionsTx(ctx, tx, run.team, run.ID)
	if err != nil {
		return err
	}
	row.expansions = expansions
	row.argumentsUnavailable = row.argumentsUnavailable || unavailable
	applyRunPresentation(run, row)
	return nil
}

func (s *Store) refreshRunPresentations(ctx context.Context, runs []*Run) error {
	if len(runs) == 0 {
		return nil
	}
	tx, err := s.beginSnapshotReadTx(ctx)
	if err != nil {
		return err
	}
	defer rollbackOrLog(tx)
	for _, run := range runs {
		row, err := readRunTx(ctx, tx, run.team, run.ID)
		if err != nil {
			return err
		}
		run.PlanSnapshot = row.Plan
		applyRunPresentation(run, row)
	}
	return tx.Commit()
}

func (s *Store) refreshTriggerPresentations(ctx context.Context, triggers []*Trigger) error {
	runs := make([]*Run, len(triggers))
	for i, trigger := range triggers {
		runs[i] = &Run{team: trigger.Team, RunSummary: runstate.RunSummary{ID: trigger.ID}}
	}
	if err := s.refreshRunPresentations(ctx, runs); err != nil {
		return err
	}
	for i, trigger := range triggers {
		trigger.Args = runs[i].Args
	}
	return nil
}
