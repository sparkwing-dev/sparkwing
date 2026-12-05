package controller

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const (
	// safety: each held read keeps a goroutine and a connection; past a cap an owner
	// is answered at once and paces its own next read, as it did before reads were held.
	maxHeldSnapshotsPerTeam = 256
	maxHeldSnapshots        = 4096
	maxHeldLogsPerCaller    = 8
	// perf: commits come in bursts while a run dispatches, and each full read holds the store's
	// connection, so a held read reads again no more often than an owner first polled before
	// reads were held, and probes for another run's commit no more often than it polled after.
	snapshotReadPace = 250 * time.Millisecond
	teamSnapshotPace = 500 * time.Millisecond
	// safety: while a ready job may not yet run on its owner, inputs with neither a signal nor
	// a clock (runner observations and free slots, credit standing, settings, labels, other
	// processes' writes) can let it run, so the held read re-checks this often.
	placementRecheck = time.Second
)

// safety: a wake must see every write that can change a run's owner snapshot, so only a
// controller that is its store's sole writer may supply one; other writers show at the bound.
type runWake interface {
	WatchRun(store.Team, string) store.RunWatch
}

type snapshotHolds struct {
	mu          sync.Mutex
	perTeam     int
	capacity    int
	held        int
	teams       map[store.Team]int
	callers     map[string]int
	stop        chan struct{}
	stopped     bool
	observeRead func(waiting bool)
}

func newSnapshotHolds(perTeam, capacity int) *snapshotHolds {
	return &snapshotHolds{perTeam: perTeam, capacity: capacity, teams: map[store.Team]int{}, callers: map[string]int{}, stop: make(chan struct{})}
}

func (h *snapshotHolds) admit(team store.Team) (<-chan struct{}, func(), bool) {
	return h.admitCaller(team, "")
}

func (h *snapshotHolds) admitCaller(team store.Team, caller string) (<-chan struct{}, func(), bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped || h.held >= h.capacity || h.teams[team] >= h.perTeam || caller != "" && h.callers[caller] >= maxHeldLogsPerCaller {
		return nil, nil, false
	}
	h.held++
	h.teams[team]++
	if caller != "" {
		h.callers[caller]++
	}
	var once sync.Once
	return h.stop, func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.held--
			if caller != "" {
				if h.callers[caller]--; h.callers[caller] == 0 {
					delete(h.callers, caller)
				}
			}
			if h.teams[team]--; h.teams[team] == 0 {
				delete(h.teams, team)
			}
		})
	}, true
}

// safety: a draining controller answers its held reads, which would otherwise outlast its
// shutdown budget, and refuses new holds.
func (h *snapshotHolds) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.stopped {
		h.stopped = true
		close(h.stop)
	}
}

func snapshotCondition(r *http.Request) (string, time.Duration) {
	tag := strings.TrimPrefix(strings.TrimSpace(r.Header.Get("If-None-Match")), "W/")
	if len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return "", 0
	}
	ms, err := strconv.ParseInt(r.Header.Get(localhostwire.SnapshotWaitHeader), 10, 64)
	if err != nil || ms <= 0 {
		return tag[1 : len(tag)-1], 0
	}
	return tag[1 : len(tag)-1], time.Duration(min(ms, localhostwire.MaxSnapshotWait.Milliseconds())) * time.Millisecond
}

// perf: an owner that names the version it holds waits here, without a transaction, until a
// commit or a placement clock can change it. safety: every answer re-reads authority and state.
func (s *Server) ownerSnapshot(w http.ResponseWriter, r *http.Request, a capability.Authorized, tenant *store.Tenant) error {
	ctx := s.placementContext(r.Context())
	team, run := store.Team(a.Target.Team), a.Target.RunID
	after, wait := snapshotCondition(r)
	rowsHeld := r.Header.Get(localhostwire.RowsHeldHeader)
	rowVersions := rowsHeld == "1" || rowsHeld != "" && rowsHeld == after
	var stop <-chan struct{}
	if wait > 0 && s.runWake != nil {
		var release func()
		var admitted bool
		if stop, release, admitted = s.snapshotHolds.admit(team); admitted {
			defer release()
		}
		if !admitted || !extendResponseDeadlines(w, wait) {
			wait = 0
		}
	} else {
		wait = 0
	}
	until := time.Now().Add(wait)
	for {
		var watch store.RunWatch
		if wait > 0 {
			// safety: armed before the read, so a commit racing it still ends the wait.
			watch = s.runWake.WatchRun(team, run)
		}
		read := time.Now()
		var result store.OwnerSnapshotRows
		var err error
		if rowVersions {
			base := ""
			if rowsHeld == after {
				base = after
			}
			result, err = tenant.ReadOwnerSnapshotRows(ctx, a.Principal.Authority, run, base, r.Header.Get(localhostwire.SpecHeldHeader), wait > 0 && read.Before(until))
		} else {
			result.Snapshot, err = tenant.ReadOwnerSnapshot(ctx, a.Principal.Authority, run)
		}
		if err != nil {
			watch.Release()
			return ownerSnapshotStorageError(a.Principal, engineLookupError(err))
		}
		snapshot := result.Snapshot
		execution := snapshot.ExecutionSnapshot()
		version := result.Version
		if version == "" {
			version = localhostwire.SnapshotVersion(execution)
		}
		waiting := version == after && wait > 0 && read.Before(until)
		if wait > 0 && s.snapshotHolds.observeRead != nil {
			s.snapshotHolds.observeRead(waiting)
		}
		if !waiting {
			watch.Release()
			w.Header().Set("ETag", `W/"`+version+`"`)
			if version == after {
				w.WriteHeader(http.StatusNotModified)
				return nil
			}
			// perf: a sealed spec never changes, so an owner that holds this one is sent none.
			if result.SpecOmitted != "" {
				w.Header().Set(localhostwire.SpecOmittedHeader, result.SpecOmitted)
			} else if held := r.Header.Get(localhostwire.SpecHeldHeader); held != "" && execution.Run.Spec != nil && held == string(execution.Run.Spec.Hash) {
				execution.Run.Spec = nil
				w.Header().Set(localhostwire.SpecOmittedHeader, held)
			}
			if result.Delta {
				w.Header().Set(localhostwire.RowsBaseHeader, after)
				writeJSON(w, http.StatusOK, localhostwire.OwnerSnapshotDelta{RunSnapshot: execution, Allowed: &result.Allowed})
				return nil
			}
			writeJSON(w, http.StatusOK, execution)
			return nil
		}
		next := nextSnapshotRead(snapshot, s.placement.hold, read, until)
		err = s.awaitSnapshotChange(ctx, tenant, a.Principal.Authority, run, watch, stop, read, next, placementWaiting(snapshot.Nodes))
		watch.Release()
		if err != nil {
			return err
		}
	}
}

// perf: returns nil when the run should be read in full again. While jobs wait on placement
// it probes only their placement, every second and after another run's commit, and returns
// once one may run on its owner.
func (s *Server) awaitSnapshotChange(ctx context.Context, tenant *store.Tenant, authority capability.AuthorityRef, run string, watch store.RunWatch, stop <-chan struct{}, read, next time.Time, waiting []runspec.NodeID) error {
	team := watch.Team
	if len(waiting) == 0 {
		// safety: another run's commit can change only placement, which matters to this owner
		// only for ready jobs it may not yet run.
		team = nil
	}
	probeAt := read.Add(placementRecheck)
	for {
		at := next
		if len(waiting) > 0 && probeAt.Before(at) {
			at = probeAt
		}
		wake, err := awaitSnapshotWake(ctx, watch.Run, watch.Authority, team, stop, read, at)
		if err != nil {
			return err
		}
		switch wake {
		case wakeRead:
			return nil
		case wakePlacement:
			team = nil
		case wakeTimer:
			if !time.Now().Before(next) {
				return nil
			}
		}
		probed, err := tenant.ProbeOwnerPlacement(ctx, authority, run, waiting)
		// safety: a failed probe or a job that may now run is answered by a full read, which
		// refuses or reports exactly as an unheld read would.
		if err != nil || slices.ContainsFunc(waiting, func(job runspec.NodeID) bool { return probed.Allowed[job] }) {
			return nil //nolint:nilerr // safety: the full read that follows reports the failure itself.
		}
		probeAt = time.Now().Add(placementRecheck)
	}
}

type snapshotWake int

const (
	wakeTimer snapshotWake = iota
	wakePlacement
	wakeRead
)

// perf: a commit to the run asks for a full read, but no sooner than snapshotReadPace after
// the last one, so a burst of commits costs one read; another run's commit asks only for a
// placement probe, no sooner than teamSnapshotPace. A revoked credential is read at once.
func awaitSnapshotWake(ctx context.Context, runCommit, revoked, teamCommit, stop <-chan struct{}, read, at time.Time) (snapshotWake, error) {
	fire := at
	timer := time.NewTimer(time.Until(fire))
	defer timer.Stop()
	earlier := func(until time.Time) {
		if until.Before(fire) {
			fire = until
			timer.Reset(time.Until(fire))
		}
	}
	wake := wakeTimer
	for {
		select {
		case <-runCommit:
			runCommit, wake = nil, wakeRead
			earlier(read.Add(snapshotReadPace))
		case <-revoked:
			return wakeRead, nil
		case <-teamCommit:
			teamCommit = nil
			wake = max(wake, wakePlacement)
			earlier(read.Add(teamSnapshotPace))
		case <-timer.C:
			return wake, nil
		case <-ctx.Done():
			return wakeTimer, context.Cause(ctx)
		case <-stop:
			return wakeTimer, &apierr.Error{Code: hosterr.Unavailable, Message: "the controller is stopping; read the snapshot again"}
		}
	}
}

// safety: a held answer must outlive the listener's read and write timeouts, which
// count from the request's start. A writer without deadlines has none to outlive.
func extendResponseDeadlines(w http.ResponseWriter, wait time.Duration) bool {
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(wait + controllerWriteTimeout)
	for _, set := range []func(time.Time) error{rc.SetReadDeadline, rc.SetWriteDeadline} {
		if err := set(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
	}
	return true
}

// safety: every clock is measured on the store's clock, which the placement read compared
// against, and moved onto this controller's clock from the read's start, so a skew between
// the two cannot make a deadline fire early or be skipped.
func nextSnapshotRead(snapshot store.RunSnapshot, hold time.Duration, read, until time.Time) time.Time {
	next := until
	consider := func(at time.Time) {
		if at.After(snapshot.StoreNow) {
			// safety: placement and authority compare with strict bounds, so read just after the instant.
			if local := read.Add(at.Sub(snapshot.StoreNow) + time.Millisecond); local.Before(next) {
				next = local
			}
		}
	}
	consider(snapshot.AuthorityUntil)
	if lapse, ok := nextPlacementChange(snapshot.Nodes, hold, snapshot.StoreNow); ok {
		consider(lapse)
	}
	return next
}

// safety: a ready job its owner may not yet run waits on placement inputs a held read cannot
// all observe, so the hold probes those jobs' placement.
func placementWaiting(nodes []runstate.NodeRow) []runspec.NodeID {
	var waiting []runspec.NodeID
	for _, node := range nodes {
		if node.Status == runstate.StatusPending && node.ReadyAt != nil && node.ClaimedBy == "" && node.CancelRequestedAt == nil && node.OwnerExecution != nil && !node.OwnerExecution.Allowed {
			waiting = append(waiting, node.Ref.NodeID)
		}
	}
	return waiting
}

// safety: covers the placement clocks a held read can compute from the run's own jobs:
// ranking window, the controller's preference hold and group queue timeouts. The rest,
// such as claimant liveness or cumulative burst and repository-tier holds, are covered by
// the placement re-check while a job waits.
func nextPlacementChange(nodes []runstate.NodeRow, hold time.Duration, now time.Time) (time.Time, bool) {
	var earliest time.Time
	consider := func(at time.Time) {
		if at.After(now) && (earliest.IsZero() || at.Before(earliest)) {
			earliest = at
		}
	}
	for _, node := range nodes {
		if node.Status != runstate.StatusPending || node.ClaimedBy != "" || node.CancelRequestedAt != nil || node.OwnerExecution != nil && node.OwnerExecution.Allowed {
			continue
		}
		if node.ReadyAt != nil {
			consider(node.ReadyAt.Add(limits.RankingWindow))
			placed := *node.ReadyAt
			if node.QueueStartedAt != nil {
				placed = *node.QueueStartedAt
			}
			if hold > 0 {
				consider(placed.Add(hold))
			}
		}
		if node.GroupWaitStartedAt != nil {
			for _, group := range node.Execution.Concurrency {
				if group.QueueTimeoutMS != nil && *group.QueueTimeoutMS > 0 {
					consider(node.GroupWaitStartedAt.Add(time.Duration(*group.QueueTimeoutMS) * time.Millisecond))
				}
			}
		}
	}
	return earliest, !earliest.IsZero()
}
