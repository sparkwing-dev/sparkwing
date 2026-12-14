package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

// RunView keeps status, attempt history and committed log identities in one snapshot.
// Snapshot contains private execution inputs; public adapters must project its seals.
type RunView struct {
	Snapshot               RunSnapshot
	Reason                 string
	SecretPreflightRefusal string
	Attempts               []runstate.NodeAttempt
	OwnerClaims            []runstate.OwnerClaimTime
	Logs                   []blob.LogSubject
	Failures               []RunFailure
	// JobResults holds each job's masked summary and annotations from its current attempt.
	JobResults []JobResult
	Waiting    *UnclaimedUnit
	// PlacementWaits retains dispatch history after a job stops waiting for its tiers.
	PlacementWaits     []PlacementWait
	CloudCapacitySince *time.Time
	// HostIneligible maps each ready job the hosting machine of a local run cannot execute to why it waits.
	HostIneligible map[string]string
}

// RunLogView holds only the run completion and ordered log subjects a log page needs.
type RunLogView struct {
	Finished bool
	Subjects []blob.LogSubject
}

// ReadRunLogView returns this tenant's run completion and log subjects from one snapshot.
func (t *Tenant) ReadRunLogView(ctx context.Context, runID string, eventsOnly bool) (RunLogView, error) {
	var view RunLogView
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return view, err
	}
	defer rollbackOrLog(tx) //nolint:contextcheck // Rollback uses the context captured by beginSnapshotReadTx.
	err = tx.QueryRowContext(ctx, `SELECT finished_at IS NOT NULL FROM runs WHERE team=? AND id=?`, t.team, runID).Scan(&view.Finished)
	if errors.Is(err, sql.ErrNoRows) {
		return view, notFound("run", runID)
	}
	if err != nil {
		return view, err
	}
	if !eventsOnly {
		view.Subjects, err = readRunLogSubjectsTx(ctx, tx, t.team, runID)
		if err != nil {
			return view, err
		}
	}
	return view, tx.Commit() //nolint:contextcheck // Commit uses the context captured by beginSnapshotReadTx.
}

// JobResult is a job's persisted masked summary and annotations written outside any step.
type JobResult struct {
	JobID       string
	Summary     string
	Annotations []nodewire.Annotation
}

// RunFailure is a persisted masked error of the run (JobID empty) or one of its jobs,
// including a generator job's failed expansion.
type RunFailure struct {
	JobID string
	Error string
}

// ReadRunView reads only this tenant's run, without exposing log storage locations.
func (t *Tenant) ReadRunView(ctx context.Context, runID string) (RunView, error) {
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return RunView{}, err
	}
	defer rollbackOrLog(tx)
	view, err := readRunViewTx(ctx, tx, t.team, runID)
	if err != nil {
		return RunView{}, err
	}
	if err := tx.Commit(); err != nil {
		return RunView{}, err
	}
	return view, nil
}

func readRunViewTx(ctx context.Context, tx *storeTx, team Team, runID string) (RunView, error) {
	var view RunView
	var err error
	if view.Snapshot, err = readSnapshotTx(ctx, tx, team, runID); err != nil {
		return RunView{}, err
	}
	if view.Snapshot.Run.FinishedAt != nil {
		var payload []byte
		err := tx.QueryRowContext(ctx, `SELECT payload FROM events WHERE team=? AND run_id=? AND node_id='' AND state_seq=?`, team, runID, view.Snapshot.Run.StateSeq).Scan(&payload)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return RunView{}, err
		}
		if len(payload) > 0 {
			var event struct {
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(payload, &event); err != nil {
				return RunView{}, err
			}
			view.Reason = event.Reason
		}
	}
	if view.Snapshot.Run.Spec == nil {
		var payload []byte
		err := tx.QueryRowContext(ctx, `SELECT payload FROM events WHERE team=? AND run_id=? AND kind=? ORDER BY seq DESC LIMIT 1`, team, runID, runstate.EventSecretPreflightRefused).Scan(&payload)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return RunView{}, err
		}
		if len(payload) != 0 {
			var refusal struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal(payload, &refusal); err != nil {
				return RunView{}, err
			}
			view.SecretPreflightRefusal = refusal.Message
		}
	}
	if view.Failures, err = readRunFailuresTx(ctx, tx, team, runID); err != nil {
		return RunView{}, err
	}
	if view.JobResults, err = readJobResultsTx(ctx, tx, team, runID); err != nil {
		return RunView{}, err
	}
	if view.Attempts, err = readRunAttemptsTx(ctx, tx, team, runID); err != nil {
		return RunView{}, err
	}
	if view.Logs, err = readRunLogSubjectsTx(ctx, tx, team, runID); err != nil {
		return RunView{}, err
	}
	if view.Waiting, err = readUnclaimedUnitTx(ctx, tx, team, view.Snapshot.Run); err != nil {
		return RunView{}, err
	}
	if view.PlacementWaits, err = readPlacementWaitsTx(ctx, tx, team, view.Snapshot.Run); err != nil {
		return RunView{}, err
	}
	if view.CloudCapacitySince, err = readCloudCapacityWaitTx(ctx, tx, team, view.Snapshot.Run); err != nil {
		return RunView{}, err
	}
	placement, err := readRunHostPlacementTx(ctx, tx, team, view.Snapshot)
	if err != nil {
		return RunView{}, err
	}
	view.HostIneligible = placement.ineligible
	if err := fillGroupWaitsTx(ctx, tx, team, &view.Snapshot, placement); err != nil {
		return RunView{}, err
	}
	if err := fillAdmissionWaitsTx(ctx, tx, team, &view.Snapshot); err != nil {
		return RunView{}, err
	}
	if view.OwnerClaims, err = readOwnerClaimTimesTx(ctx, tx, team, runID); err != nil {
		return RunView{}, err
	}
	return view, nil
}

func readRunFailuresTx(ctx context.Context, tx *storeTx, team Team, runID string) ([]RunFailure, error) {
	rows, err := tx.queryContext(ctx, `SELECT '',error FROM runs WHERE team=? AND id=? AND error<>'' UNION ALL SELECT node_id,error FROM nodes WHERE team=? AND run_id=? AND error<>''`, team, runID, team, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	failures := []RunFailure{}
	for rows.Next() {
		var failure RunFailure
		if err := rows.Scan(&failure.JobID, &failure.Error); err != nil {
			return nil, err
		}
		failures = append(failures, failure)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return readExpansionFailuresTx(ctx, tx, team, runID, failures)
}

// safety: reads the expansion row, not the job's result, so a retry reusing the successful generator
// does not inherit a stale error.
func readExpansionFailuresTx(ctx context.Context, tx *storeTx, team Team, runID string, failures []RunFailure) ([]RunFailure, error) {
	rows, err := tx.queryContext(ctx, `SELECT node_id,expansion_failure FROM nodes WHERE team=? AND run_id=? AND expansion='failed' AND error='' AND expansion_failure IS NOT NULL`, team, runID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		var failure ExpansionFailure
		if err := json.Unmarshal(body, &failure); err != nil {
			return nil, errors.Join(fmt.Errorf("decode job %s expansion failure: %w", id, err), rows.Close())
		}
		failures = append(failures, RunFailure{JobID: id, Error: "expansion failed: " + failure.MaskedError})
	}
	return failures, errors.Join(rows.Err(), rows.Close())
}

func readJobResultsTx(ctx context.Context, tx *storeTx, team Team, runID string) ([]JobResult, error) {
	rows, err := tx.queryContext(ctx, `SELECT node_id,summary,annotations_json FROM nodes WHERE team=? AND run_id=? AND (summary<>'' OR annotations_json IS NOT NULL) ORDER BY node_id`, team, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := []JobResult{}
	for rows.Next() {
		var result JobResult
		var annotations []byte
		if err := rows.Scan(&result.JobID, &result.Summary, &annotations); err != nil {
			return nil, err
		}
		if len(annotations) > 0 {
			if err := json.Unmarshal(annotations, &result.Annotations); err != nil {
				return nil, fmt.Errorf("decode job %s annotations: %w", result.JobID, err)
			}
		}
		results = append(results, result)
	}
	return results, errors.Join(rows.Err(), rows.Close())
}

// ListRunViews reads a bounded tenant page in descending number order within exclusive lower and inclusive upper bounds.
func (t *Tenant) ListRunViews(ctx context.Context, after, through int64, limit int) ([]RunView, error) {
	if after < 0 || through < after || limit < 1 {
		return nil, fmt.Errorf("run page requires ordered nonnegative bounds and a positive limit")
	}
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackOrLog(tx)
	tx.listing = true
	rows, err := tx.queryContext(ctx, `SELECT id FROM runs WHERE team=? AND number>? AND number<=?`+notRetiringSQL+` ORDER BY number DESC LIMIT ?`, t.team, after, through, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	views := make([]RunView, 0, len(ids))
	for _, id := range ids {
		view, err := readRunViewTx(ctx, tx, t.team, id)
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, tx.Commit()
}

func readRunAttemptsTx(ctx context.Context, tx *storeTx, team Team, runID string) ([]runstate.NodeAttempt, error) {
	rows, err := tx.queryContext(ctx, `SELECT node_id,attempt,generation,holder,capability_prefix,executor_kind,executor_name,executor_location,started_at,finished_at,outcome,failure_reason FROM node_attempts WHERE team=? AND run_id=? ORDER BY node_id,attempt`, team, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	attempts := []runstate.NodeAttempt{}
	for rows.Next() {
		attempt := runstate.NodeAttempt{Identity: runspec.AttemptIdentity{Team: string(team), RunID: runID}}
		var started int64
		var finished sql.NullInt64
		if err := rows.Scan(&attempt.Identity.NodeID, &attempt.Identity.Attempt, &attempt.Identity.Generation, &attempt.Holder, &attempt.CapabilityPrefix, &attempt.ExecutorKind, &attempt.ExecutorName, &attempt.ExecutorLocation, &started, &finished, &attempt.Outcome, &attempt.FailureReason); err != nil {
			return nil, err
		}
		attempt.StartedAt = time.Unix(0, started).UTC()
		attempt.FinishedAt = stateTime(finished)
		attempts = append(attempts, attempt)
	}
	return attempts, errors.Join(rows.Err(), rows.Close())
}

func readRunLogSubjectsTx(ctx context.Context, tx *storeTx, team Team, runID string) ([]blob.LogSubject, error) {
	rows, err := tx.queryContext(ctx, `SELECT subject_kind,node_id,attempt,generation,unit_kind,source_node_id,source_generation FROM log_streams WHERE team=? AND run_id=? ORDER BY created_at,id`, team, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	subjects := []blob.LogSubject{}
	for rows.Next() {
		subject := blob.LogSubject{Team: string(team), RunID: runID}
		var node, kind, source sql.NullString
		var attempt, sourceGeneration sql.NullInt64
		var generation int64
		if err := rows.Scan(&subject.Kind, &node, &attempt, &generation, &kind, &source, &sourceGeneration); err != nil {
			return nil, err
		}
		switch subject.Kind {
		case blob.LogJobAttempt:
			subject.Attempt = &runspec.AttemptIdentity{Team: string(team), RunID: runID, NodeID: node.String, Attempt: attempt.Int64, Generation: generation}
		case blob.LogOwnerUnit:
			subject.Unit = &blob.LogUnit{Kind: blob.LogUnitKind(kind.String), Generation: generation}
			if subject.Unit.Kind == blob.LogEval {
				subject.Unit.Source = &blob.LogSource{NodeID: source.String, Generation: sourceGeneration.Int64}
			}
		default:
			return nil, authorityError(hosterr.IntegrityFailure, "invalid persisted log subject")
		}
		subjects = append(subjects, subject)
	}
	return subjects, errors.Join(rows.Err(), rows.Close())
}

// safety: original awards survive lease settlement and exchange; only their public
// timing/fence fields are selected, never credential material or live authority.
func readOwnerClaimTimesTx(ctx context.Context, tx *storeTx, team Team, run string) ([]runstate.OwnerClaimTime, error) {
	rows, err := tx.queryContext(ctx, `SELECT unit_kind,COALESCE(bind_node,''),COALESCE(eval_unit_generation,bind_generation),CASE WHEN unit_kind='eval' THEN bind_generation ELSE 0 END,created_at FROM capabilities WHERE team=? AND bind_run=? AND audience='controller' AND issuance='award' AND unit_kind IN ('trigger','plan','eval') AND created_at>0 AND COALESCE(eval_unit_generation,bind_generation)>0 ORDER BY created_at,unit_kind,bind_node,bind_generation`, team, run)
	if err != nil {
		return nil, err
	}
	var claims []runstate.OwnerClaimTime
	for rows.Next() {
		var claim runstate.OwnerClaimTime
		var at int64
		if err := rows.Scan(&claim.Kind, &claim.JobID, &claim.Generation, &claim.SourceGeneration, &at); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		claim.AwardedAt = time.Unix(0, at).UTC()
		claims = append(claims, claim)
	}
	return claims, errors.Join(rows.Err(), rows.Close())
}
