package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// Retention keep reasons: each one protects a run from automatic retention.
const (
	KeepPinned          = "pinned"
	KeepLatestSuccess   = "latest_success"
	KeepLastFinished    = "last_finished"
	KeepPipelinePin     = "pipeline_success_pin"
	KeepLiveDependent   = "live_dependent"
	KeepClaimedWork     = "claimed_work"
	KeepUploading       = "uploading"
	KeepLive            = "live"
	keepLiveSearchLimit = 10000
)

// safety: newerOnBranchSQL is true when another run of r's pipeline and branch finished after r, in finish then id
// order.
// safety: the probe uses the branch's finish index alone, because one index holding both a pipeline and a branch
// name could exceed PostgreSQL's B-tree entry limit for the longest names admission accepts.
const newerOnBranchSQL = `SELECT 1 FROM runs s WHERE s.team = r.team AND s.git_branch = r.git_branch AND s.finished_at IS NOT NULL
AND (s.finished_at > r.finished_at OR (s.finished_at = r.finished_at AND s.id > r.id)) AND s.pipeline = r.pipeline`

// safety: floorProtectedSQL is true for a finished run r that is the last finished run, or the latest successful run,
// of its pipeline and branch; runs with no branch form their own group per pipeline.
const floorProtectedSQL = `(NOT EXISTS (` + newerOnBranchSQL + `)
OR (r.status = 'success' AND NOT EXISTS (` + newerOnBranchSQL + ` AND s.status = 'success')))`

// safety: heldProtectedSQL is true for a run r that an explicit keep holds. Undelivered effects and webhook deliveries
// never hold a run: webhook deliveries expire within a day of the finish, before any run reaches the age limit. A
// GitHub check or profile update is retried until delivered, so one still undelivered at the age limit is dropped with
// the run, and after an outage longer than the retention age the check stays at its last delivered state.
const heldProtectedSQL = `(EXISTS (SELECT 1 FROM run_pins k WHERE k.team = r.team AND k.run_id = r.id)
OR EXISTS (SELECT 1 FROM pipeline_success_pins p WHERE p.team = r.team AND p.run_id = r.id))`

// safety: retirementProtectedSQL is true for a run r that automatic retention must keep whatever its age. It filters
// candidates cheaply; runKeepReasonsTx is the full rule, read again under the run's lock before a mark.
const retirementProtectedSQL = `(` + heldProtectedSQL + ` OR ` + floorProtectedSQL + `)`

// safety: keepReasonsSQL reads every keep rule of one run that a row lookup can answer.
const keepReasonsSQL = `SELECT r.finished_at,r.parent_run_id,
EXISTS (SELECT 1 FROM run_pins k WHERE k.team = r.team AND k.run_id = r.id),
EXISTS (SELECT 1 FROM pipeline_success_pins p WHERE p.team = r.team AND p.run_id = r.id),
r.finished_at IS NOT NULL AND r.status = 'success' AND NOT EXISTS (` + newerOnBranchSQL + ` AND s.status = 'success'),
r.finished_at IS NOT NULL AND NOT EXISTS (` + newerOnBranchSQL + `)
FROM runs r WHERE r.team = ? AND r.id = ?`

// safety: runKeepReasonsTx lists why retention must keep a finished run, or why a live run is not a candidate at all.
// The checks that walk lineage or live work run only here, on one run, never inside a selection over history.
func runKeepReasonsTx(ctx context.Context, tx *storeTx, team Team, id string, now time.Time) ([]string, error) {
	var finished sql.NullInt64
	var parent sql.NullString
	var pinned, pipelinePin, latestSuccess, lastFinished bool
	err := tx.QueryRowContext(ctx, keepReasonsSQL, team, id).Scan(&finished, &parent, &pinned, &pipelinePin, &latestSuccess, &lastFinished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("run", id)
	}
	if err != nil {
		return nil, err
	}
	if !finished.Valid {
		return []string{KeepLive}, nil
	}
	var reasons []string
	for _, held := range []struct {
		on     bool
		reason string
	}{{pinned, KeepPinned}, {pipelinePin, KeepPipelinePin}, {latestSuccess, KeepLatestSuccess}, {lastFinished, KeepLastFinished}} {
		if held.on {
			reasons = append(reasons, held.reason)
		}
	}
	claimed, uploads, err := runWorkInFlightTx(ctx, tx, team, id, now)
	if err != nil {
		return nil, err
	}
	if claimed {
		reasons = append(reasons, KeepClaimedWork)
	}
	if uploads > 0 {
		reasons = append(reasons, KeepUploading)
	}
	live, err := runFeedsLiveWorkTx(ctx, tx, team, id, parent.String)
	if err != nil {
		return nil, err
	}
	if live != "" {
		reasons = append(reasons, KeepLiveDependent)
	}
	return reasons, nil
}

// safety: workInFlightSQL reads whether a run's work is still claimed and when its last unfinished upload expires.
const workInFlightSQL = `SELECT
EXISTS (SELECT 1 FROM nodes WHERE team = ? AND run_id = ? AND claimed_by IS NOT NULL)
OR EXISTS (SELECT 1 FROM triggers WHERE team = ? AND id = ? AND claimed_by IS NOT NULL)
OR EXISTS (SELECT 1 FROM eval_units WHERE team = ? AND run_id = ? AND claimed_by IS NOT NULL),
(SELECT MAX(expires_at) FROM uploads WHERE team = ? AND expires_at > ? AND run_id = ? AND committed_at = 0 AND abandoned_at IS NULL)`

// safety: runWorkInFlightTx reports whether any of the run's work is still claimed, and when its last unfinished upload
// expires, or zero when none is in progress.
func runWorkInFlightTx(ctx context.Context, tx *storeTx, team Team, id string, now time.Time) (bool, int64, error) {
	var claimed bool
	var uploads sql.NullInt64
	err := tx.QueryRowContext(ctx, workInFlightSQL,
		team, id, team, id, team, id, team, now.UnixNano(), id).Scan(&claimed, &uploads)
	return claimed, uploads.Int64, err
}

// safety: runFeedsLiveWorkTx names a live run that depends on the run, or returns empty: a live run reached through
// retries, replays or child runs started from it, at any depth, or a live parent above it that may still read its
// outputs.
func runFeedsLiveWorkTx(ctx context.Context, tx *storeTx, team Team, id, parent string) (string, error) {
	seen := map[string]bool{id: true}
	for up := parent; up != "" && !seen[up]; {
		seen[up] = true
		var status string
		var next sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT status,parent_run_id FROM runs WHERE team = ? AND id = ?`, team, up).Scan(&status, &next)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return "", err
		}
		if status == "pending" || status == "running" {
			return up, nil
		}
		up = next.String
	}
	frontier := []string{id}
	for len(frontier) > 0 {
		if len(seen) > keepLiveSearchLimit {
			// safety: a lineage too large to walk is kept rather than judged unreferenced.
			return id, nil
		}
		var next []string
		for _, edge := range runDependentEdges {
			args := []any{team}
			for _, run := range frontier {
				args = append(args, run)
			}
			rows, err := tx.queryContext(ctx, dependentRunsSQL(edge, len(frontier)), args...)
			if err != nil {
				return "", err
			}
			live := ""
			for rows.Next() {
				var dependent, status string
				if err := rows.Scan(&dependent, &status); err != nil {
					return "", errors.Join(err, rows.Close())
				}
				if live == "" && (status == "pending" || status == "running") {
					live = dependent
				}
				if !seen[dependent] {
					seen[dependent] = true
					next = append(next, dependent)
				}
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil || live != "" {
				return live, err
			}
		}
		frontier = next
	}
	return "", nil
}

// safety: runDependentEdges are the columns through which a run reads another: each probe names one so it seeks that
// column's index, whose partial predicate the probe repeats.
var runDependentEdges = []string{"retry_of", "parent_run_id", "replay_of_run_id"}

// safety: dependentRunsSQL selects runs whose edge column names one of n runs; the edge's partial index predicate is
// repeated so the probe seeks it.
func dependentRunsSQL(edge string, n int) string {
	return `SELECT id,status FROM runs WHERE team = ? AND ` + edge + ` IN (?` + strings.Repeat(",?", n-1) + `) AND ` + edge + ` IS NOT NULL AND ` + edge + ` <> ''`
}

// safety: lockRunSourcesTx locks every run a new retry of source reads from, through retries, replays and parents, and
// refuses when retention has marked any of them, so marking and the new dependency serialize on the same row locks.
func lockRunSourcesTx(ctx context.Context, tx *storeTx, team Team, source string) error {
	seen := map[string]bool{}
	for frontier := []string{source}; len(frontier) > 0; {
		id := frontier[0]
		frontier = frontier[1:]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if err := lockStateRunTx(ctx, tx, team, id); errors.Is(err, ErrNotFound) && id != source {
			continue
		} else if err != nil {
			return err
		}
		if err := refuseRetiringRunTx(ctx, tx, team, id); err != nil {
			return err
		}
		var retryOf, replayOf string
		var parent sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT retry_of,parent_run_id,replay_of_run_id FROM runs WHERE team = ? AND id = ?`, team, id).Scan(&retryOf, &parent, &replayOf); err != nil {
			return err
		}
		frontier = append(frontier, retryOf, parent.String, replayOf)
	}
	return nil
}

// safety: refuseRunDeletionTx refuses a person's deletion of a run that is pinned, that a live run reads from, or that
// still has uploads in progress. Each refusal names what it waits on.
func refuseRunDeletionTx(ctx context.Context, tx *storeTx, team Team, id, parent string, now time.Time) error {
	var pinned bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM run_pins WHERE team = ? AND run_id = ?)`, team, id).Scan(&pinned); err != nil {
		return err
	}
	if pinned {
		return authorityError(apierr.Conflict, "run "+id+" is pinned; unpin it with sparkwing runs unpin --run "+id+" before deleting it")
	}
	live, err := runFeedsLiveWorkTx(ctx, tx, team, id, parent)
	if err != nil {
		return err
	}
	if live != "" {
		return authorityError(apierr.Conflict, "run "+id+" is a source of run "+live+", which is still active; try again once it finishes")
	}
	_, uploads, err := runWorkInFlightTx(ctx, tx, team, id, now)
	if err != nil {
		return err
	}
	if uploads > 0 {
		return authorityError(apierr.Conflict, fmt.Sprintf("run %s still has uploads in progress; try again after %s", id, time.Unix(0, uploads).UTC().Format(time.RFC3339)))
	}
	return nil
}

// RunPin reports whether a person has asked retention to keep a run.
type RunPin struct {
	RunID    string    `json:"run_id"`
	Pinned   bool      `json:"pinned"`
	PinnedBy string    `json:"pinned_by,omitempty"`
	PinnedAt time.Time `json:"pinned_at,omitzero"`
}

// PinAuthorizedRun pins or unpins a run under the authority that may delete it: its creator or a team admin. A
// pinned run is kept by retention and refused by deletion until it is unpinned. A run retention is already deleting
// cannot be pinned. Pinning or unpinning twice reports the current pin.
func (t *Tenant) PinAuthorizedRun(ctx context.Context, a capability.Authorized, pinned bool) (RunPin, error) {
	method, action := "PUT", "pinning"
	if !pinned {
		method, action = "DELETE", "unpinning"
	}
	var out RunPin
	err := t.s.inTx(ctx, func(tx *storeTx) error {
		p, run, err := t.authorizeRunControlTx(ctx, tx, a, method, "/api/v1/runs/{run}/pin", action)
		if err != nil {
			return err
		}
		out = RunPin{RunID: run.ID}
		if !pinned {
			_, err := tx.execContext(ctx, `DELETE FROM run_pins WHERE team = ? AND run_id = ?`, t.team, run.ID)
			return err
		}
		if err := refuseRetiringRunTx(ctx, tx, t.team, run.ID); err != nil {
			return err
		}
		now := tx.now(ctx)
		if _, err := tx.execContext(ctx, `INSERT INTO run_pins(team,run_id,pinned_by,pinned_at) VALUES (?,?,?,?) ON CONFLICT(team,run_id) DO NOTHING`, t.team, run.ID, p.Capability.Subject.ID, now.UnixNano()); err != nil {
			return err
		}
		var at int64
		if err := tx.QueryRowContext(ctx, `SELECT pinned_by,pinned_at FROM run_pins WHERE team = ? AND run_id = ?`, t.team, run.ID).Scan(&out.PinnedBy, &at); err != nil {
			return err
		}
		out.Pinned, out.PinnedAt = true, time.Unix(0, at).UTC()
		return nil
	})
	return out, err
}
