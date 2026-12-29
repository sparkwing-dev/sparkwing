package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
)

// ClaimAttentionGrace is how long a ready job stays unclaimed before its missing runner is reported.
const ClaimAttentionGrace = 30 * time.Second

const (
	eventJobReady        = "job_ready"
	eventApprovalPending = "job_approval_pending"
	eventJobClaimed      = "job_claimed"
	eventJobRequeued     = "job_requeued"
	eventJobRevoked      = "job_revoked"
)

type jobTimeline struct {
	attempts []runstate.NodeAttempt
	ready    time.Time
	// safety: a resumed job queues and is granted again, so only the claim's first grant ends its wait to start.
	admitted, granted, queued time.Time
	queuePayload              []byte
}

func (t jobTimeline) lastClaim() (ended time.Time, first *runstate.NodeAttempt, attempts int) {
	for i, attempt := range t.attempts {
		if attempt.Identity.Generation == t.attempts[len(t.attempts)-1].Identity.Generation {
			return ended, &t.attempts[i], len(t.attempts) - i
		}
		if attempt.FinishedAt != nil {
			ended = *attempt.FinishedAt
		}
	}
	return ended, nil, 0
}

// safety: an early check starts the attempt before the machine admits it, so a job still queued then has not left
// the queue and this is zero. Once that attempt ends, its stored start is already the admission.
func (t jobTimeline) started() time.Time {
	_, first, _ := t.lastClaim()
	switch {
	case first == nil:
		return time.Time{}
	case first.FinishedAt == nil && t.admitted.After(first.StartedAt):
		return t.admitted
	case first.FinishedAt == nil && t.admitted.IsZero() && t.queued.After(first.StartedAt):
		return time.Time{}
	}
	return first.StartedAt
}

// perf: every cause is read once per run, so a view's query count does not grow with its jobs.
type runJobWaits struct {
	view         *RunView
	placement    runHostPlacement
	timelines    map[runspec.NodeID]*jobTimeline
	attention    map[runspec.NodeID]string
	groupKeys    map[runspec.NodeID][]string
	children     map[runspec.NodeID]childWait
	dependencies map[string][]string
	unfinished   map[string]bool
	unowned      bool
	behind       bool
	groupsOpen   bool
}

type jobWait struct {
	cause  runstate.WaitCause
	detail string
	since  time.Time
}

type childWait struct {
	run   string
	since time.Time
}

// safety: this is the only writer of a run view's wait reasons, so each waiting job shows exactly one. It persists
// nothing: a stored reason would outlive its cause.
func fillJobWaitsTx(ctx context.Context, tx *storeTx, team Team, view *RunView) error {
	run, nodes := view.Snapshot.Run, view.Snapshot.Nodes
	// perf: a listing shows no finished run's waits, so its history costs no events read.
	if run.Request.Request.Mode == runspec.IntakePublish || len(nodes) == 0 || run.FinishedAt != nil && tx.listing {
		return nil
	}
	w := runJobWaits{view: view}
	if err := w.readTimelines(ctx, tx, team); err != nil {
		return err
	}
	if run.FinishedAt == nil {
		if err := w.readCauses(ctx, tx, team); err != nil {
			return err
		}
	}
	for i := range nodes {
		node, timeline := &nodes[i], w.timelines[nodes[i].Ref.NodeID]
		if node.Status == runstate.StatusRunning || node.Status == runstate.StatusDone {
			if started := timeline.started(); !started.IsZero() && !timeline.ready.IsZero() {
				node.Waited = new(max(0, started.Sub(timeline.ready)))
			}
		}
		if run.FinishedAt != nil || node.Status == runstate.StatusDone {
			continue
		}
		wait, err := w.reason(ctx, tx, team, *node)
		if err != nil {
			return err
		}
		if wait.cause != "" {
			node.WaitCause, node.StatusDetail = wait.cause, wait.detail
			if !wait.since.IsZero() {
				node.WaitingSince = &wait.since
			}
		}
	}
	return nil
}

// safety: the order is the contract. A cause that would still hold the job if every later one cleared comes first, so
// the reason shown is the one to act on.
func (w *runJobWaits) reason(ctx context.Context, tx *storeTx, team Team, node runstate.NodeRow) (jobWait, error) {
	id, timeline := node.Ref.NodeID, w.timelines[node.Ref.NodeID]
	if node.Status == runstate.StatusRunning {
		return w.pause(node, timeline), nil
	}
	var since time.Time
	for _, ready := range []*time.Time{node.QueueStartedAt, node.ReadyAt, &timeline.ready} {
		if ready != nil && !ready.IsZero() {
			since = *ready
			break
		}
	}
	run, now := w.view.Snapshot.Run, w.view.Snapshot.StoreNow
	switch {
	case run.CancelRequestedAt != nil || node.CancelRequestedAt != nil:
		return jobWait{runstate.WaitCancellation, "cancellation requested, waiting to be cancelled", since}, nil
	case node.StatusDetail == "paused":
		return jobWait{runstate.WaitPaused, node.StatusDetail, since}, nil
	case node.Status == runstate.StatusApprovalPending:
		return jobWait{runstate.WaitApproval, "waiting for approval", timeline.ready}, nil
	case node.ClaimedBy != "":
		return w.claimedReason(ctx, tx, team, node, timeline, since)
	case node.ReadyAt == nil:
		cause, detail := w.unreadyReason(node)
		return jobWait{cause, detail, since}, nil
	case w.placement.ineligible[string(id)] != "":
		return jobWait{runstate.WaitPlacement, w.placement.ineligible[string(id)], since}, nil
	case w.attention[id] != "":
		return jobWait{runstate.WaitPlacement, w.attention[id], since}, nil
	case node.ReadyAt.After(now):
		return jobWait{runstate.WaitScheduledStart, "waiting for its scheduled start at " + node.ReadyAt.Format(time.RFC3339), since}, nil
	case w.unowned && hostOnlyRun(run):
		return jobWait{runstate.WaitRunOwner, "waiting for a runner to pick up this run", since}, nil
	}
	if claimWait := runClaimWait(run).Value; w.groupsOpen && !groupWaitExpired(node, now) && (claimWait <= 0 || node.QueueStartedAt != nil && node.QueueStartedAt.Add(claimWait).After(now)) {
		scope, err := fullGroupTx(ctx, tx, team, node, w.placement.host)
		if err != nil || scope != "" {
			return jobWait{runstate.WaitConcurrencyGroup, groupReason(scope), since}, err
		}
	}
	if w.behind {
		return jobWait{runstate.WaitRunLimit, "waiting behind other jobs of this run, which starts only as many jobs at once as its machine and --workers allow", since}, nil
	}
	return jobWait{runstate.WaitClaim, "ready, waiting to be claimed", since}, nil
}

func (w *runJobWaits) claimedReason(ctx context.Context, tx *storeTx, team Team, node runstate.NodeRow, timeline *jobTimeline, since time.Time) (jobWait, error) {
	if keys := w.groupKeys[node.Ref.NodeID]; len(keys) > 0 {
		_, scope, _, _, _ := runspec.ParseConcurrencyKey(keys[0])
		var host string
		for _, key := range keys {
			if _, keyScope, identity, _, ok := runspec.ParseConcurrencyKey(key); ok && keyScope == "box" {
				host = identity
			}
		}
		// safety: a queued job waits in all of its groups at once, so name the one that is full.
		full, err := fullGroupTx(ctx, tx, team, node, host)
		if full != "" {
			scope = full
		}
		return jobWait{runstate.WaitConcurrencyGroup, groupReason(scope), since}, err
	}
	switch {
	case timeline.queued.After(timeline.granted):
		reason, err := timeline.machineReason()
		return jobWait{runstate.WaitMachineCapacity, reason, since}, err
	case !timeline.granted.IsZero():
		return jobWait{runstate.WaitStart, "admitted by its machine, waiting to start", since}, nil
	}
	return jobWait{runstate.WaitUnknown, "unknown: a runner claimed this job, and nothing recorded says what holds it", since}, nil
}

func (w *runJobWaits) unreadyReason(node runstate.NodeRow) (runstate.WaitCause, string) {
	var needs []string
	dependencies, readable := w.dependencies[string(node.Ref.NodeID)]
	for _, id := range dependencies {
		if w.unfinished[id] {
			needs = append(needs, id)
		}
	}
	const shown = 3
	switch {
	case len(needs) > shown:
		return runstate.WaitDependencies, fmt.Sprintf("waiting for jobs it needs: %s and %d more", strings.Join(needs[:shown], ", "), len(needs)-shown)
	case len(needs) > 0:
		return runstate.WaitDependencies, "waiting for jobs it needs: " + strings.Join(needs, ", ")
	case w.unowned:
		return runstate.WaitRunOwner, "waiting for a runner to pick up this run"
	case len(w.groupKeys[""]) > 0:
		_, scope, _, _, _ := runspec.ParseConcurrencyKey(w.groupKeys[""][0])
		return runstate.WaitConcurrencyGroup, "this run is " + groupReason(scope)
	}
	if !readable {
		return runstate.WaitUnknown, "unknown: the jobs this job needs could not be read"
	}
	return runstate.WaitRelease, "waiting for the run to release it"
}

func (w *runJobWaits) pause(node runstate.NodeRow, timeline *jobTimeline) jobWait {
	_, first, attempts := timeline.lastClaim()
	if first == nil || node.StatusDetail == "paused" || node.CancelRequestedAt != nil || w.view.Snapshot.Run.CancelRequestedAt != nil {
		return jobWait{}
	}
	if attempts > 1 {
		current := timeline.attempts[len(timeline.attempts)-1].StartedAt
		if retry := current.Add(limits.RetryWait(node.Execution.RetryBackoff.Value, attempts-1)); retry.After(w.view.Snapshot.StoreNow) {
			return jobWait{runstate.WaitRetryBackoff, "waiting to retry at " + retry.Format(time.RFC3339), current}
		}
	}
	if child, waiting := w.children[node.Ref.NodeID]; waiting {
		return jobWait{runstate.WaitChildRun, "waiting for child run " + child.run, child.since}
	}
	if !timeline.queued.After(timeline.granted) || timeline.queued.Before(*node.StartedAt) {
		return jobWait{}
	}
	since := timeline.queued
	if timeline.admitted.IsZero() && !timeline.ready.IsZero() {
		since = timeline.ready
	}
	reason, err := timeline.machineReason()
	if err != nil {
		return jobWait{}
	}
	return jobWait{runstate.WaitMachineCapacity, reason, since}
}

func groupReason(scope string) string {
	return "waiting for concurrency group capacity (" + scope + " scope)"
}

func (t jobTimeline) machineReason() (string, error) {
	var payload struct {
		Reason   string `json:"blocking_reason"`
		Key      string `json:"key"`
		Position int    `json:"position"`
	}
	if err := json.Unmarshal(t.queuePayload, &payload); err != nil {
		return "", err
	}
	if payload.Reason == "" {
		payload.Reason = fmt.Sprintf("queue position %d, waiting on %s", payload.Position, payload.Key)
	}
	return "waiting for local CPU admission: " + payload.Reason, nil
}

func fullGroupTx(ctx context.Context, tx *storeTx, team Team, node runstate.NodeRow, host string) (string, error) {
	for _, group := range node.Execution.Concurrency {
		if !preclaimQueueGroup(group) || group.Scope == "box" && host == "" {
			continue
		}
		if tx.claimCapacity == nil {
			// safety: this fixed read snapshot reuses observations and collects no claim exclusions.
			tx.claimCapacity = &claimCapacitySearch{accounting: make(map[claimCapacityKey]concurrencyAccounting), queues: make(map[claimCapacityKey]queueOrder)}
		}
		if fits, err := claimGroupFitTx(ctx, tx, team, node.Ref, group, host); err != nil || !fits {
			return group.Scope, err
		}
	}
	return "", nil
}

func (w *runJobWaits) readTimelines(ctx context.Context, tx *storeTx, team Team) error {
	w.timelines = make(map[runspec.NodeID]*jobTimeline, len(w.view.Snapshot.Nodes))
	for _, node := range w.view.Snapshot.Nodes {
		w.timelines[node.Ref.NodeID] = &jobTimeline{}
	}
	for _, attempt := range w.view.Attempts {
		if timeline := w.timelines[runspec.NodeID(attempt.Identity.NodeID)]; timeline != nil {
			timeline.attempts = append(timeline.attempts, attempt)
		}
	}
	return scanRowsTx(ctx, tx, func(scan func(...any) error) error {
		var id runspec.NodeID
		var kind string
		var timestamp int64
		var payload []byte
		if err := scan(&id, &kind, &timestamp, &payload); err != nil {
			return err
		}
		timeline, at := w.timelines[id], time.Unix(0, timestamp).UTC()
		if timeline == nil {
			return nil
		}
		// safety: a job that lost its runner becomes ready again; its new wait starts after that attempt ended.
		if ended, _, _ := timeline.lastClaim(); at.Before(ended) {
			return nil
		}
		switch kind {
		case eventJobReady, eventApprovalPending:
			if timeline.ready.IsZero() {
				timeline.ready = at
			}
		// safety: each end of a claim discards its queue record, so a missing job_claimed cannot lend it to the next claim.
		case eventJobClaimed, eventJobRequeued, eventJobRevoked:
			timeline.admitted, timeline.granted, timeline.queued = time.Time{}, time.Time{}, time.Time{}
		case runstate.EventAdmissionQueued:
			timeline.queued, timeline.queuePayload = at, payload
		case runstate.EventAdmissionGranted:
			timeline.granted = at
			if timeline.admitted.IsZero() {
				timeline.admitted = at
			}
		}
		return nil
	}, `SELECT node_id,kind,ts,CASE WHEN kind=? THEN payload END FROM events WHERE team=? AND run_id=? AND kind IN (?,?,?,?,?,?,?) ORDER BY seq`,
		runstate.EventAdmissionQueued, team, w.view.Snapshot.Run.ID, eventJobReady, eventApprovalPending, eventJobClaimed, eventJobRequeued, eventJobRevoked, runstate.EventAdmissionQueued, runstate.EventAdmissionGranted)
}

func (w *runJobWaits) readCauses(ctx context.Context, tx *storeTx, team Team) error {
	run, now := w.view.Snapshot.Run, w.view.Snapshot.StoreNow
	hostOnly := hostOnlyRun(run)
	var err error
	if w.placement, err = readRunHostPlacementTx(ctx, tx, team, w.view.Snapshot); err != nil {
		return err
	}
	w.unowned = run.Owner != nil && run.Owner.Kind == runstate.OwnerTrigger && run.Owner.Holder == ""
	w.unfinished = map[string]bool{}
	var ready, grouped, unready, claimed, running bool
	for _, node := range w.view.Snapshot.Nodes {
		w.unfinished[string(node.Ref.NodeID)] = node.Status != runstate.StatusDone
		switch {
		case node.Status == runstate.StatusRunning:
			running = true
		case node.Status != runstate.StatusPending:
		case node.ClaimedBy != "":
			claimed = true
		case node.ReadyAt == nil:
			unready = true
		default:
			ready = true
			grouped = grouped || len(node.Execution.Concurrency) > 0
		}
	}
	if unready {
		// safety: display reads tolerate malformed declarations; such a job's cause is unknown.
		if graph, err := w.view.Snapshot.Scheduling(); err == nil {
			w.dependencies = graph.Dependencies()
		}
	}
	if unready || claimed {
		w.groupKeys = map[runspec.NodeID][]string{}
		if err := scanRowsTx(ctx, tx, func(scan func(...any) error) error {
			var id runspec.NodeID
			var key string
			err := scan(&id, &key)
			w.groupKeys[id] = append(w.groupKeys[id], key)
			return err
		}, `SELECT node_id,key FROM concurrency_waiters WHERE team=? AND run_id=? ORDER BY key`, team, run.ID); err != nil {
			return err
		}
	}
	if ready {
		w.attention = map[runspec.NodeID]string{}
		if err := scanRowsTx(ctx, tx, func(scan func(...any) error) error {
			var id runspec.NodeID
			var reason string
			err := scan(&id, &reason)
			w.attention[id] = reason
			return err
		}, `SELECT node_id,attention_reason FROM nodes WHERE team=? AND run_id=? AND ready_at IS NOT NULL AND claimed_by IS NULL AND `+nodeNotDone+` AND attention_reason!=''`, team, run.ID); err != nil {
			return err
		}
		if unit := w.view.Waiting; unit != nil && unit.Kind == capability.UnitNode && now.Sub(unit.Since) >= ClaimAttentionGrace && w.attention[runspec.NodeID(unit.NodeID)] == "" {
			if held := unit.CreditHold + unit.NoEligible; held != "" {
				w.attention[runspec.NodeID(unit.NodeID)] = "waiting: " + held
			}
		}
	}
	// safety: with no live owner placement, a host run's box is unknown and nothing can claim its jobs.
	if grouped && (!hostOnly || w.placement.ineligible != nil) {
		w.groupsOpen = true
		// safety: host eligibility already applies the execution deadline.
		if !hostOnly {
			if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM triggers WHERE team=? AND id=? AND expires_at<=?)`, team, run.ID, now.UnixNano()).Scan(&w.groupsOpen); err != nil {
				return err
			}
		}
	}
	if running {
		w.children = map[runspec.NodeID]childWait{}
		if err := scanRowsTx(ctx, tx, func(scan func(...any) error) error {
			var id runspec.NodeID
			var child childWait
			var created int64
			err := scan(&id, &child.run, &created)
			child.since = time.Unix(0, created).UTC()
			if _, found := w.children[id]; !found {
				w.children[id] = child
			}
			return err
		}, `SELECT COALESCE(parent_node_id,''),id,created_at FROM runs c WHERE team=? AND parent_run_id=? AND status IN ('pending','running') AND retry_of='' AND `+attachedChildSQL(tx.dialect)+` ORDER BY number`, team, run.ID); err != nil {
			return err
		}
	}
	w.behind = ready && hostOnly && w.runAtItsLimit()
	return nil
}

// safety: the owner stores no record of its limits, so this infers them from what holds them: a claim the machine has
// not admitted holds a claim slot, and each claimed job holds a --workers slot.
func (w *runJobWaits) runAtItsLimit() bool {
	held := 0
	for _, node := range w.view.Snapshot.Nodes {
		if node.ClaimedBy == "" || node.Status == runstate.StatusDone {
			continue
		}
		held++
		timeline := w.timelines[node.Ref.NodeID]
		if len(w.groupKeys[node.Ref.NodeID]) == 0 && (node.Status == runstate.StatusPending || timeline.started().IsZero()) {
			return true
		}
	}
	spec := w.view.Snapshot.Run.Spec
	return spec != nil && spec.Resolved.Settings.Options.Workers.Value > 0 && held >= spec.Resolved.Settings.Options.Workers.Value
}

func scanRowsTx(ctx context.Context, tx *storeTx, visit func(func(...any) error) error, query string, args ...any) (err error) {
	rows, err := tx.queryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		if err := visit(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}
