package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// RetirementReasonAge marks a run that finished longer ago than the deployment's run retention age.
const RetirementReasonAge = "max_age_days"

// safety: each bound keeps one retirement transaction short enough that other writers wait milliseconds, not
// seconds, behind it; a large run takes several steps rather than one long transaction.
const (
	retireLogBatch   = 100
	retireNodeBatch  = 100
	retireEventBatch = 2000
	retireMarkPage   = 50
	retireMarkPerTx  = 20
	retireScanLimit  = 500
	// safety: retireMarkedCeiling caps how many runs may be marked at once. A worker that deletes as fast as it marks
	// stays under two of its 100-run batches, so the cap never holds it back; when deletes keep failing, as in an
	// object storage outage, marking stops there instead of making the whole expired history unavailable early.
	retireMarkedCeiling = 200
	// safety: retireBackoffCeiling caps how long a run whose step keeps failing waits before its next try.
	retireBackoffCeiling = time.Hour
)

// RunRetirement names a run that retention has marked for deletion. The mark is durable, so a restarted
// controller finishes what an earlier one started.
type RunRetirement struct {
	Team       Team
	RunID      string
	Reason     string
	MarkedAt   time.Time
	FinishedAt time.Time
}

// RetirementProgress reports one bounded step of a retirement.
type RetirementProgress struct {
	// Done means the run and its mark are gone.
	Done bool
	// Waiting means every remaining log object still has a live upload URL; the run is retried on a later pass.
	Waiting bool
	// WaitUntil is when the youngest remaining upload URL expires, set with Waiting.
	WaitUntil time.Time
	// Busy means another transaction holds the run; the run is retried on a later pass.
	Busy bool
	// LogObjects counts log objects deleted in this step.
	LogObjects int
	// ReleasedBytes is the run's stored event bytes, reported once the run is gone.
	ReleasedBytes int64
}

// safety: retirementRotation remembers the last team marked from, so a pass that fills its limit early does not keep
// serving the teams that sort first, and where each team's scan stopped, so a team whose oldest runs are all kept
// does not have the same candidates rechecked every pass.
type retirementRotation struct {
	mu      sync.Mutex
	last    Team
	cursors map[Team]retirementKeyset
}

func (r *retirementRotation) get() Team {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

func (r *retirementRotation) set(team Team) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = team
}

func (r *retirementRotation) cursor(team Team) retirementKeyset {
	r.mu.Lock()
	defer r.mu.Unlock()
	if at, ok := r.cursors[team]; ok {
		return at
	}
	return retirementKeyset{finished: math.MinInt64}
}

// safety: a scan that ran out of candidates starts over from the oldest run next pass, so runs whose keeps lapsed
// behind the cursor are found again.
func (r *retirementRotation) setCursor(team Team, at retirementKeyset, exhausted bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if exhausted {
		delete(r.cursors, team)
		return
	}
	if r.cursors == nil {
		r.cursors = map[Team]retirementKeyset{}
	}
	r.cursors[team] = at
}

// MarkExpiredRuns marks up to limit runs that finished longer ago than operator.run_retention_days, oldest first
// within each team, with teams taking turns. A zero setting marks nothing and writes nothing. Each run is checked
// against every keep rule under its row lock, and a run another transaction holds is left for a later pass. It never
// lets more than 200 runs stay marked at once, so marking stops while deletion is failing.
func (o *Operator) MarkExpiredRuns(ctx context.Context, limit int) ([]RunRetirement, error) {
	if limit <= 0 {
		return nil, ErrInvalidInput
	}
	var days, held int64
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		if days, err = numericSettingTx(ctx, tx, storageRunRetentionKey, 0); err != nil || days == 0 {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM run_retirements`).Scan(&held)
	})
	if err != nil || days == 0 {
		return nil, err
	}
	if limit = min(limit, retireMarkedCeiling-int(held)); limit <= 0 {
		return nil, nil
	}
	var teams []Team
	err = o.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		teams, err = retirementTeamsTx(ctx, tx, o.s.retirement.get())
		return err
	})
	if err != nil {
		return nil, err
	}
	// safety: each team is marked in its own short transaction, which also keeps run locks within one team, as the
	// financial lock order requires.
	var marked []RunRetirement
	share := max(1, limit/max(len(teams), 1))
	saturated := map[Team]bool{}
	for round := range 2 {
		for _, team := range teams {
			budget := min(share, limit-len(marked))
			if round == 1 {
				if !saturated[team] {
					continue
				}
				budget = limit - len(marked)
			}
			if budget <= 0 {
				break
			}
			runs, err := o.markTeamExpired(ctx, team, days, budget)
			if err != nil {
				return nil, err
			}
			marked, saturated[team] = append(marked, runs...), len(runs) >= budget
			o.s.retirement.set(team)
		}
	}
	return marked, nil
}

// safety: retentionCandidateSQL reads a team's expired runs oldest first after a keyset position, and flags each one
// already marked or kept. The flags are output columns, not filters, so LIMIT bounds every row the query reads even
// when the whole history is kept. The plain finished_at >= bound lets PostgreSQL start the index scan at the cursor;
// the keyset OR alone is only a filter there, which reads every run before the cursor.
const retentionCandidateSQL = `SELECT r.id,r.finished_at,
CASE WHEN EXISTS (SELECT 1 FROM run_retirements m WHERE m.team = r.team AND m.run_id = r.id) OR ` + retirementProtectedSQL + ` THEN 1 ELSE 0 END
FROM runs r WHERE r.team = ? AND r.finished_at IS NOT NULL AND r.finished_at >= ?
AND (r.finished_at > ? OR (r.finished_at = ? AND r.id > ?)) AND r.finished_at < ?
ORDER BY r.finished_at,r.id LIMIT ?`

// safety: markTeamExpired marks up to limit of a team's expired runs, oldest first, in transactions of a few candidates
// each. On PostgreSQL every run lock first takes the team's row, so each transaction holds up the team's other
// writers only for its few candidates.
func (o *Operator) markTeamExpired(ctx context.Context, team Team, days int64, limit int) ([]RunRetirement, error) {
	var marked []RunRetirement
	after, exhausted := o.s.retirement.cursor(team), false
	defer func() { o.s.retirement.setCursor(team, after, exhausted) }()
	for scanned := 0; len(marked) < limit && scanned < retireScanLimit; {
		var runs []RunRetirement
		var next retirementKeyset
		var seen int
		err := o.s.inTx(ctx, func(tx *storeTx) error {
			now := tx.now(ctx)
			cutoff, err := retentionBoundary(now, days)
			if err != nil {
				return err
			}
			runs, next, seen, err = markOldestTx(ctx, tx, team, cutoff.UnixNano(), now, after, min(limit-len(marked), retireMarkPerTx))
			return err
		})
		if err != nil {
			return nil, err
		}
		marked, after, scanned = append(marked, runs...), next, scanned+seen
		if seen == 0 {
			exhausted = true
			break
		}
	}
	return marked, nil
}

// safety: retirementKeyset is a position in a team's runs ordered by finish time, then id.
type retirementKeyset struct {
	finished int64
	id       string
}

// safety: markOldestTx marks up to limit of a team's runs that finished before cutoff, after the keyset position, that
// no keep holds. It reads at most retireMarkPage runs, kept or not, and returns the position it reached and how many
// it examined, so a history of kept runs costs each transaction one page and the cursor still moves past them.
func markOldestTx(ctx context.Context, tx *storeTx, team Team, cutoff int64, now time.Time, after retirementKeyset, limit int) ([]RunRetirement, retirementKeyset, int, error) {
	rows, err := tx.queryContext(ctx, retentionCandidateSQL, team, after.finished, after.finished, after.finished, after.id, cutoff, retireMarkPage)
	if err != nil {
		return nil, after, 0, err
	}
	type candidate struct {
		run  RunRetirement
		skip bool
	}
	var candidates []candidate
	for rows.Next() {
		c := candidate{run: RunRetirement{Team: team, Reason: RetirementReasonAge, MarkedAt: now}}
		var finished, skip int64
		if err := rows.Scan(&c.run.RunID, &finished, &skip); err != nil {
			return nil, after, 0, errors.Join(err, rows.Close())
		}
		c.run.FinishedAt, c.skip = time.Unix(0, finished), skip != 0
		candidates = append(candidates, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, after, 0, err
	}
	var marked []RunRetirement
	seen := 0
	for _, c := range candidates {
		if len(marked) >= limit {
			break
		}
		seen++
		run := c.run
		after = retirementKeyset{finished: run.FinishedAt.UnixNano(), id: run.RunID}
		if c.skip {
			continue
		}
		ok, err := markRunRetirementTx(ctx, tx, run, now)
		if err != nil {
			return nil, after, seen, err
		}
		if ok {
			marked = append(marked, run)
		}
	}
	return marked, after, seen, nil
}

// safety: retirementTeamsTx lists every team, starting after the team the previous pass ended on.
func retirementTeamsTx(ctx context.Context, tx *storeTx, after Team) ([]Team, error) {
	rows, err := tx.queryContext(ctx, `SELECT name FROM teams`)
	if err != nil {
		return nil, err
	}
	var teams []Team
	for rows.Next() {
		var team Team
		if err := rows.Scan(&team); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		teams = append(teams, team)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	slices.Sort(teams)
	split, _ := slices.BinarySearch(teams, after+"\x00")
	return append(teams[split:], teams[:split]...), nil
}

// safety: the mark is written under the run's row lock after every keep rule is read again, so a writer that
// protects the run under the same lock either commits first and is seen, or waits and then sees the mark.
func markRunRetirementTx(ctx context.Context, tx *storeTx, run RunRetirement, now time.Time) (bool, error) {
	err := lockWorkRowTx(ctx, tx, storeLockKey{tier: lockRun, keys: [3]string{string(run.Team), run.RunID}}, true)
	if errors.Is(err, errCapacityAdmissionBusy) || errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	reasons, err := runKeepReasonsTx(ctx, tx, run.Team, run.RunID, now)
	if err != nil || len(reasons) > 0 {
		return false, err
	}
	res, err := tx.execContext(ctx, `INSERT INTO run_retirements(team,run_id,reason,marked_at,next_at) VALUES (?,?,?,?,?) ON CONFLICT(team,run_id) DO NOTHING`, run.Team, run.RunID, run.Reason, run.MarkedAt.UnixNano(), run.MarkedAt.UnixNano())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 1 {
		tx.noteLogChange(run.Team, run.RunID)
	}
	return n == 1, err
}

// safety: pendingRetirementsSQL selects marked runs due by now in due order, which the due index already holds.
const pendingRetirementsSQL = `SELECT m.team,m.run_id,m.reason,m.marked_at,COALESCE(r.finished_at,0) FROM run_retirements m
LEFT JOIN runs r ON r.team = m.team AND r.id = m.run_id WHERE m.next_at <= ? ORDER BY m.next_at,m.team,m.run_id LIMIT ?`

// PendingRetirements lists marked runs due for their next step, least recently stepped first, so every marked run
// takes its turn and one that keeps failing waits out its backoff instead of holding back the rest.
func (o *Operator) PendingRetirements(ctx context.Context, limit int) ([]RunRetirement, error) {
	if limit <= 0 {
		return nil, ErrInvalidInput
	}
	var out []RunRetirement
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		out = nil
		rows, err := tx.queryContext(ctx, pendingRetirementsSQL, tx.now(ctx).UnixNano(), limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var run RunRetirement
			var marked, finished int64
			if err := rows.Scan(&run.Team, &run.RunID, &run.Reason, &marked, &finished); err != nil {
				return errors.Join(err, rows.Close())
			}
			run.MarkedAt, run.FinishedAt = time.Unix(0, marked), time.Unix(0, finished)
			out = append(out, run)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	return out, err
}

type retiringLogSlot struct {
	stream, key string
	index       int64
}

// RetireRun takes one bounded step toward deleting a marked run and reports whether it is gone. Log objects go
// first, outside any transaction, and each slot stops counting only after its object is deleted; a slot whose
// upload URL could still store an object waits for its deadline. The run's rows then go in bounded batches, and
// the run row and its mark go last, together. A nil logs means the deployment stores no log objects.
func (o *Operator) RetireRun(ctx context.Context, run RunRetirement, logs blob.LogObjectDeleter) (RetirementProgress, error) {
	progress, err := o.retireRunStep(ctx, run, logs)
	if progress.Done || ctx.Err() != nil {
		return progress, err
	}
	return progress, errors.Join(err, o.rescheduleRetirement(ctx, run, progress, err != nil))
}

// DeferRetirement backs off a marked run whose step failed before the store saw it, such as removing the run's
// local directory, exactly as a failed step inside the store backs off.
func (o *Operator) DeferRetirement(ctx context.Context, run RunRetirement) error {
	return o.rescheduleRetirement(ctx, run, RetirementProgress{}, true)
}

// safety: rescheduleRetirement puts a run that is not gone behind the others: at once after progress, at its upload
// deadline while waiting, a second later when busy, and after a doubling backoff, up to an hour, after a failure.
func (o *Operator) rescheduleRetirement(ctx context.Context, run RunRetirement, progress RetirementProgress, failed bool) error {
	return o.s.inTx(ctx, func(tx *storeTx) error {
		now := tx.now(ctx)
		next := now
		var attempts int64
		if err := tx.QueryRowContext(ctx, `SELECT attempts FROM run_retirements WHERE team = ? AND run_id = ?`, run.Team, run.RunID).Scan(&attempts); errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		switch {
		case failed:
			attempts++
			next = now.Add(min(time.Second<<min(attempts, 12), retireBackoffCeiling))
		case progress.Waiting:
			attempts, next = 0, progress.WaitUntil
		case progress.Busy:
			next = now.Add(time.Second)
		default:
			attempts = 0
		}
		_, err := tx.execContext(ctx, `UPDATE run_retirements SET attempts = ?, next_at = ? WHERE team = ? AND run_id = ?`, attempts, next.UnixNano(), run.Team, run.RunID)
		return err
	})
}

func (o *Operator) retireRunStep(ctx context.Context, run RunRetirement, logs blob.LogObjectDeleter) (RetirementProgress, error) {
	var slots []retiringLogSlot
	var waitUntil time.Time
	var progress RetirementProgress
	err := o.s.inTx(ctx, func(tx *storeTx) error {
		var err error
		progress = RetirementProgress{}
		if slots, waitUntil, err = retiringLogSlotsTx(ctx, tx, run); err != nil || len(slots) > 0 || !waitUntil.IsZero() {
			return err
		}
		progress, err = retireRunRowsTx(ctx, tx, run)
		return err
	})
	if err != nil {
		return RetirementProgress{}, err
	}
	if len(slots) == 0 {
		if !waitUntil.IsZero() {
			return RetirementProgress{Waiting: true, WaitUntil: waitUntil}, nil
		}
		return progress, nil
	}
	var failed error
	deleted := slots[:0:0]
	for _, slot := range slots {
		if logs != nil {
			if err := logs.DeleteLogObject(ctx, string(run.Team), run.RunID, slot.key); err != nil {
				failed = errors.Join(failed, err)
				continue
			}
		}
		deleted = append(deleted, slot)
	}
	err = o.s.inTx(ctx, func(tx *storeTx) error {
		progress = RetirementProgress{}
		for _, slot := range deleted {
			if _, err := tx.execContext(ctx, `DELETE FROM log_slots WHERE team = ? AND run_id = ? AND stream_id = ? AND n = ? AND object_key = ?`, run.Team, run.RunID, slot.stream, slot.index, slot.key); err != nil {
				return err
			}
		}
		var remaining int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM log_slots WHERE team = ? AND run_id = ?`, run.Team, run.RunID).Scan(&remaining); err != nil || remaining > 0 || failed != nil {
			return err
		}
		// safety: with every log object gone the run is frozen, so its rows go in the same transaction.
		var err error
		progress, err = retireRunRowsTx(ctx, tx, run)
		return err
	})
	progress.LogObjects = len(deleted)
	if err != nil {
		return RetirementProgress{}, errors.Join(failed, err)
	}
	return progress, failed
}

// safety: retiringLogSlotsSQL reads a run's log slots in primary key order, so the batch limit needs no sort.
const retiringLogSlotsSQL = `SELECT stream_id,n,object_key,created_at FROM log_slots WHERE team = ? AND run_id = ? ORDER BY stream_id,n LIMIT ?`

// safety: retiringLogSlotsTx reads up to one batch of the run's log slots in key order and returns those whose upload
// URLs have expired, with the earliest time a slot whose URL is still live can follow, or zero when none is waiting.
func retiringLogSlotsTx(ctx context.Context, tx *storeTx, run RunRetirement) ([]retiringLogSlot, time.Time, error) {
	// safety: a slot younger than the URL lifetime could still receive an object after its deletion.
	now := tx.now(ctx)
	signedBefore := now.Add(-limits.LogUploadURLTTL).UnixNano()
	rows, err := tx.queryContext(ctx, retiringLogSlotsSQL, run.Team, run.RunID, retireLogBatch)
	if err != nil {
		return nil, time.Time{}, err
	}
	var slots []retiringLogSlot
	var waitUntil time.Time
	for rows.Next() {
		var slot retiringLogSlot
		var created int64
		if err := rows.Scan(&slot.stream, &slot.index, &slot.key, &created); err != nil {
			return nil, time.Time{}, errors.Join(err, rows.Close())
		}
		if created > signedBefore {
			if ready := time.Unix(0, created).Add(limits.LogUploadURLTTL); waitUntil.IsZero() || ready.Before(waitUntil) {
				waitUntil = ready
			}
			continue
		}
		slots = append(slots, slot)
	}
	return slots, waitUntil, errors.Join(rows.Err(), rows.Close())
}

// safety: retireRunRowsTx deletes one batch of a marked run's jobs or events, or, once none remain, the run and its
// mark.
func retireRunRowsTx(ctx context.Context, tx *storeTx, run RunRetirement) (RetirementProgress, error) {
	var marked int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM run_retirements WHERE team = ? AND run_id = ?`, run.Team, run.RunID).Scan(&marked); err != nil {
		return RetirementProgress{}, err
	}
	if marked == 0 {
		return RetirementProgress{Done: true}, nil
	}
	err := lockWorkRowTx(ctx, tx, storeLockKey{tier: lockRun, keys: [3]string{string(run.Team), run.RunID}}, true)
	if errors.Is(err, errCapacityAdmissionBusy) {
		return RetirementProgress{Busy: true}, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		_, err := tx.execContext(ctx, `DELETE FROM run_retirements WHERE team = ? AND run_id = ?`, run.Team, run.RunID)
		return RetirementProgress{Done: err == nil}, err
	}
	if err != nil {
		return RetirementProgress{}, err
	}
	var slots int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM log_slots WHERE team = ? AND run_id = ?`, run.Team, run.RunID).Scan(&slots); err != nil || slots > 0 {
		return RetirementProgress{}, err
	}
	more, err := retireNodeBatchTx(ctx, tx, run)
	if err != nil || more {
		return RetirementProgress{}, err
	}
	res, err := tx.execContext(ctx, `DELETE FROM events WHERE team = ? AND run_id = ? AND seq IN (SELECT seq FROM events WHERE team = ? AND run_id = ? ORDER BY seq LIMIT ?)`, run.Team, run.RunID, run.Team, run.RunID, retireEventBatch)
	if err != nil {
		return RetirementProgress{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == retireEventBatch {
		return RetirementProgress{}, err
	}
	var released int64
	// safety: the run's event bytes live in run_event_counters, which the run delete below cascades away, so read them
	// first; runs.event_bytes is a stale pre-upgrade column.
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT event_bytes FROM run_event_counters WHERE team = ? AND run_id = ?),0)`, run.Team, run.RunID).Scan(&released); err != nil {
		return RetirementProgress{}, err
	}
	contexts, requirements, err := claimReferencesTx(ctx, tx, `SELECT claim_context,claim_requirements FROM triggers WHERE team = ? AND id = ?`, run.Team, run.RunID)
	if err != nil {
		return RetirementProgress{}, err
	}
	tx.noteRunChange(run.Team, run.RunID)
	if _, err := tx.execContext(ctx, `DELETE FROM runs WHERE team = ? AND id = ?`, run.Team, run.RunID); err != nil {
		return RetirementProgress{}, err
	}
	if _, err := tx.execContext(ctx, `DELETE FROM run_retirements WHERE team = ? AND run_id = ?`, run.Team, run.RunID); err != nil {
		return RetirementProgress{}, err
	}
	if err := deleteUnusedClaimReferencesTx(ctx, tx, run.Team, contexts, requirements); err != nil {
		return RetirementProgress{}, err
	}
	return RetirementProgress{Done: true, ReleasedBytes: released}, nil
}

// safety: retireNodeBatchTx deletes up to one batch of the run's jobs, with every row that cascades from them, and
// reports whether a full batch went so more may remain.
func retireNodeBatchTx(ctx context.Context, tx *storeTx, run RunRetirement) (bool, error) {
	rows, err := tx.queryContext(ctx, `SELECT node_id,claim_context,claim_requirements FROM nodes WHERE team = ? AND run_id = ? ORDER BY node_id LIMIT ?`, run.Team, run.RunID, retireNodeBatch)
	if err != nil {
		return false, err
	}
	var nodes []any
	var contexts, requirements []string
	for rows.Next() {
		var node, context, requirement string
		if err := rows.Scan(&node, &context, &requirement); err != nil {
			return false, errors.Join(err, rows.Close())
		}
		nodes = append(nodes, node)
		contexts, requirements = appendClaimReference(contexts, context), appendClaimReference(requirements, requirement)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(nodes) == 0 {
		return false, err
	}
	tx.noteRunChange(run.Team, run.RunID)
	args := append([]any{run.Team, run.RunID}, nodes...)
	if _, err := tx.execContext(ctx, `DELETE FROM nodes WHERE team = ? AND run_id = ? AND node_id IN (?`+strings.Repeat(",?", len(nodes)-1)+`)`, args...); err != nil {
		return false, err
	}
	if err := deleteUnusedClaimReferencesTx(ctx, tx, run.Team, contexts, requirements); err != nil {
		return false, err
	}
	return len(nodes) == retireNodeBatch, nil
}

func claimReferencesTx(ctx context.Context, tx *storeTx, query string, args ...any) ([]string, []string, error) {
	var context, requirement string
	err := tx.QueryRowContext(ctx, query, args...).Scan(&context, &requirement)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return appendClaimReference(nil, context), appendClaimReference(nil, requirement), nil
}

func appendClaimReference(ids []string, id string) []string {
	if id == "" || slices.Contains(ids, id) {
		return ids
	}
	return append(ids, id)
}

// safety: deleteUnusedClaimReferencesTx deletes only the claim contexts and requirement sets the retired rows named,
// and only once nothing else references them, so the cost follows the retired run rather than the team's history.
func deleteUnusedClaimReferencesTx(ctx context.Context, tx *storeTx, team Team, contexts, requirements []string) error {
	for _, id := range contexts {
		if err := deleteUnusedClaimContextTx(ctx, tx, team, id); err != nil {
			return err
		}
	}
	for _, id := range requirements {
		if err := tx.QueryRowContext(ctx, `SELECT id FROM claim_requirements WHERE team = ? AND id = ?`+tx.forUpdate(), team, id).Scan(&id); errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return err
		}
		if _, err := tx.execContext(ctx, `DELETE FROM claim_requirements WHERE team = ? AND id = ?
AND NOT EXISTS (SELECT 1 FROM nodes WHERE team = ? AND claim_requirements_ref = ?)
AND NOT EXISTS (SELECT 1 FROM triggers WHERE team = ? AND claim_requirements_ref = ?)
AND NOT EXISTS (SELECT 1 FROM claim_contexts WHERE team = ? AND requirements = ?)`, team, id, team, id, team, id, team, id); err != nil {
			return err
		}
	}
	return nil
}

// safety: notRetiringSQL leaves out of a runs listing every run retention is deleting, whose history may be partly
// gone.
const notRetiringSQL = ` AND NOT EXISTS (SELECT 1 FROM run_retirements m WHERE m.team = runs.team AND m.run_id = runs.id)`

// safety: retiringRunNotFound answers a read of a run retention is deleting: it is no longer available, and saying why
// keeps a reader from mistaking missing logs or jobs for a fault.
func retiringRunNotFound(id string) error {
	return authorityError(apierr.NotFound, "run "+id+" is being deleted by retention and is no longer available")
}

// safety: refuseRetiringRunTx refuses anything new for a run retention has marked: a retry, a pin, a log or an upload.
// Marking is final, so nothing written after it would outlive the run.
func refuseRetiringRunTx(ctx context.Context, tx *storeTx, team Team, run string) error {
	var marked int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM run_retirements WHERE team = ? AND run_id = ?`, team, run).Scan(&marked); err != nil {
		return err
	}
	if marked != 0 {
		return authorityError(apierr.Conflict, "run "+run+" is being deleted by retention, so it can no longer be retried, pinned or written to; start a new run instead")
	}
	return nil
}
