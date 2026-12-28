package admission

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sparkwing-dev/sparkwing/internal/critpath"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type Config struct {
	TotalCores float64

	TotalMemoryBytes uint64

	TokenGen func() string

	Scheduling SchedulingPolicy
}

type Ledger struct {
	mu                 sync.Mutex
	totalMilliCores    int64
	totalMemory        uint64
	headroomMilliCores int64
	headroomMemory     uint64
	usedMilliCores     int64
	usedMemory         uint64
	sems               map[string]*semaphore
	leases             map[LeaseID]*lease
	tokens             map[string]LeaseID
	memberOf           map[string]LeaseID
	waiters            []*waiter
	priorityOverrides  map[string]int
	retainedPriorities map[string]bool
	leaseSeq           uint64
	arrivalSeq         uint64
	admitSeq           uint64
	eventSeq           uint64
	tokenGen           func() string
	scheduling         SchedulingPolicy
	restoredBurstLimit int64
}

// Used returns the resources held by live leases.
func (l *Ledger) Used() (float64, uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return float64(l.usedMilliCores) / 1000, l.usedMemory
}

type spec struct {
	runArrival    uint64
	id            string
	admit         uint64
	ownerID       string
	ownerAdmit    uint64
	priority      int
	class         WorkloadClass
	expectedP99MS int64
	rank          int64
	burstCores    bool
	milliCores    int64
	softCores     bool
	strictCores   bool
	memory        uint64
	claims        []claim
}

type claim struct {
	key      string
	capacity int
	cost     int
	policy   Policy
}

type lease struct {
	seq         uint64
	admit       uint64
	ownerID     string
	ownerAdmit  uint64
	id          LeaseID
	token       string
	requestID   string
	milliCores  int64
	softCores   bool
	strictCores bool
	burstCores  bool
	memory      uint64
	claims      []claim
	members     map[string]struct{}
	parents     map[string]string
	// safety: dependents are runs attached below this lease that were handed its claims, so when the lease
	// ends or is evicted they are told to end too, rather than keep running under claims nobody holds.
	dependents map[string]struct{}
	// safety: members whose ancestor's lease ended or was evicted, kept with the member's own lease, so a member
	// away during a daemon restart learns it was cancelled when it reattaches, for as long as it holds a lease.
	orphaned map[string]struct{}
}

type semaphore struct {
	lastCapacity int
	holds        []*hold
}

type hold struct {
	lease        LeaseID
	cost         int
	capacity     int
	superseded   bool
	supersededBy LeaseID
}

type waiter struct {
	arrival         uint64
	backfillCount   uint64
	backfillDelayMS int64
	yielded         uint64
	spec            spec
}

type resource string

const (
	resourceCores  resource = "cores"
	resourceMemory resource = "memory"
)

func semResource(key string) resource { return resource("semaphore:" + key) }

const maxMilliCores = int64(1) << 50

func New(cfg Config) (*Ledger, error) {
	mc, err := toMilliCores(cfg.TotalCores)
	if err != nil {
		return nil, fmt.Errorf("%w: total cores %v", errInvalidConfig, cfg.TotalCores)
	}
	gen := cfg.TokenGen
	if gen == nil {
		gen = randomToken
	}
	return &Ledger{
		totalMilliCores:    mc,
		totalMemory:        cfg.TotalMemoryBytes,
		headroomMilliCores: mc,
		headroomMemory:     cfg.TotalMemoryBytes,
		sems:               map[string]*semaphore{},
		leases:             map[LeaseID]*lease{},
		tokens:             map[string]LeaseID{},
		memberOf:           map[string]LeaseID{},
		priorityOverrides:  map[string]int{},
		tokenGen:           gen,
		scheduling:         cfg.Scheduling,
	}, nil
}

// SetSchedulingPolicy changes future backfill decisions without disturbing
// leases, queue order, or already-spent delay budgets.
func (l *Ledger) SetSchedulingPolicy(policy SchedulingPolicy) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.scheduling = policy
	l.sortWaiters()
	l.mustHoldInvariants()
}

func randomToken() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("admission: token entropy unavailable: %v", err))
	}
	return hex.EncodeToString(buf)
}

func toMilliCores(cores float64) (int64, error) {
	if math.IsNaN(cores) || math.IsInf(cores, 0) || cores < 0 {
		return 0, fmt.Errorf("%w: cores %v", ErrInvalidRequest, cores)
	}
	m := math.Round(cores * 1000)
	if m > float64(maxMilliCores) {
		return 0, fmt.Errorf("%w: cores %v out of range", ErrInvalidRequest, cores)
	}
	return int64(m), nil
}

func (l *Ledger) Submit(req Request) (Decision, []Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	s, err := l.normalize(req)
	if err != nil {
		return Decision{}, nil, err
	}
	if err := l.checkFreshID(s.id); err != nil {
		return Decision{}, nil, err
	}
	s.ownerAdmit = l.ownerAdmissionRank(s.ownerID)
	if s.ownerAdmit == 0 {
		s.ownerAdmit = l.admitSeq + 1
	}
	s.runArrival = req.RunArrival
	if s.runArrival == 0 {
		s.runArrival = s.ownerAdmit
	}
	s.admit = l.admitSeq + 1
	if l.agingEnabled() || l.scheduling.PriorityAgingAfter != 0 {
		return l.submitWithAging(s)
	}

	if !l.fifoBlocked(s) && l.fits(s) {
		l.admitSeq++
		s.admit = l.admitSeq
		backfillEvents := l.recordFreshBackfill(s)
		grantedLease, evicted, events := l.grant(s, EventGranted)
		events = append(backfillEvents, events...)
		events = append(events, l.promote()...)
		l.mustHoldInvariants()
		return Decision{Kind: DecisionGranted, Lease: grantedLease, Evicted: evicted}, events, nil
	}

	if decision, rejected := l.terminalClaimDecision(s); rejected {
		l.mustHoldInvariants()
		return decision, nil, nil
	}

	l.admitSeq++
	s.admit = l.admitSeq
	return l.queueRequest(s, false)
}

func (l *Ledger) submitWithAging(s spec) (Decision, []Event, error) {
	if l.fifoBlocked(s) || !l.fits(s) {
		if decision, rejected := l.terminalClaimDecision(s); rejected {
			l.mustHoldInvariants()
			return decision, nil, nil
		}
	}

	l.admitSeq++
	s.admit = l.admitSeq
	l.sortWaiters()
	if !l.fifoBlocked(s) && l.fits(s) {
		backfillEvents := l.recordFreshBackfill(s)
		grantedLease, evicted, events := l.grant(s, EventGranted)
		events = append(backfillEvents, events...)
		events = append(events, l.promote()...)
		l.mustHoldInvariants()
		return Decision{Kind: DecisionGranted, Lease: grantedLease, Evicted: evicted}, events, nil
	}
	if decision, rejected := l.terminalClaimDecision(s); rejected {
		l.mustHoldInvariants()
		return decision, nil, nil
	}

	return l.queueRequest(s, true)
}

func (l *Ledger) queueRequest(s spec, promote bool) (Decision, []Event, error) {
	l.arrivalSeq++
	arrived := &waiter{arrival: l.arrivalSeq, spec: s}
	reordered := s.rank > 0 && l.rankWaiters(arrived)
	l.waiters = append(l.waiters, arrived)
	l.sortWaiters()
	ev := l.newEvent(EventQueued, s.id)
	ev.Position = l.queuePosition(arrived.spec)
	events := []Event{ev}
	// safety: reordering can put a fitting waiter at the head even without a capacity change.
	if promote || reordered {
		events = append(events, l.promote()...)
	}
	l.mustHoldInvariants()
	if leaseID, granted := l.memberOf[s.id]; granted {
		le := l.leases[leaseID]
		return Decision{Kind: DecisionGranted, Lease: Lease{ID: le.id, Token: le.token}}, events, nil
	}

	return Decision{Kind: DecisionQueued, Position: ev.Position}, events, nil
}

func (l *Ledger) terminalClaimDecision(s spec) (Decision, bool) {
	for _, c := range s.claims {
		if c.policy != policyFail && c.policy != policySkip {
			continue
		}
		if l.fifoBlockedOnKey(c.key) || !l.semBudgetFits(c) {
			kind := DecisionFailed
			if c.policy == policySkip {
				kind = DecisionSkipped
			}
			return Decision{Kind: kind, Key: c.key}, true
		}
	}
	return Decision{}, false
}

// CancelWaiter removes the named waiters and then promotes whatever now fits,
// so cancelling several at once never grants one of them on capacity another
// frees.
func (l *Ledger) CancelWaiter(ids ...string) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()

	queued := len(l.waiters)
	l.waiters = slices.DeleteFunc(l.waiters, func(w *waiter) bool { return slices.Contains(ids, w.spec.id) })
	var events []Event
	if len(l.waiters) < queued {
		events = l.promote()
		l.pruneOverrides()
	}
	l.mustHoldInvariants()
	return events
}

func (l *Ledger) Attach(id LeaseID, memberID, parentID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if memberID == "" {
		return fmt.Errorf("%w: empty member id", ErrInvalidRequest)
	}
	le, ok := l.leases[id]
	if !ok {
		return fmt.Errorf("%w: %s", errUnknownLease, id)
	}
	if err := l.checkFreshID(memberID); err != nil {
		return err
	}
	parentID, err := l.resolveParent(le, parentID)
	if err != nil {
		return err
	}
	le.members[memberID] = struct{}{}
	le.parents[memberID] = parentID
	l.memberOf[memberID] = id
	l.mustHoldInvariants()
	return nil
}

// ResolveParent finds the nearest live ancestor or lease root for a child attach.
func (l *Ledger) ResolveParent(id LeaseID, parentID string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	le, ok := l.leases[id]
	if !ok {
		return "", fmt.Errorf("%w: %s", errUnknownLease, id)
	}
	return l.resolveParent(le, parentID)
}

func (l *Ledger) resolveParent(le *lease, parentID string) (string, error) {
	root := le.ownerID
	if root == "" {
		root = le.requestID
	}
	for parentID != "" {
		if id, live := l.memberOf[parentID]; live {
			if id != le.id {
				if parentID != le.ownerID {
					return "", fmt.Errorf("%w: parent %q on %s", errUnknownMember, parentID, le.id)
				}
			}
			return parentID, nil
		}
		if parentID == root || parentID == le.requestID {
			return root, nil
		}
		if next, known := le.parents[parentID]; known {
			parentID = next
			continue
		}
		for _, other := range l.leases {
			if other.id != le.id {
				_, known := other.parents[parentID]
				if known || parentID == other.requestID {
					return "", fmt.Errorf("%w: parent %q on %s", errUnknownMember, parentID, le.id)
				}
			}
		}
		break
	}
	return root, nil
}

func (l *Ledger) Release(id LeaseID, memberID string) ([]Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	le, ok := l.leases[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", errUnknownLease, id)
	}
	if _, ok := le.members[memberID]; !ok {
		return nil, fmt.Errorf("%w: %q on %s", errUnknownMember, memberID, id)
	}
	delete(le.members, memberID)
	delete(l.memberOf, memberID)
	for departed := memberID; departed != ""; {
		referenced := false
		for _, parent := range le.parents {
			if parent == departed {
				referenced = true
				break
			}
		}
		if referenced {
			break
		}
		parent, known := le.parents[departed]
		if !known {
			break
		}
		delete(le.parents, departed)
		if _, live := le.members[parent]; live {
			break
		}
		departed = parent
	}
	delete(le.orphaned, memberID)
	for _, other := range l.leases {
		delete(other.dependents, memberID)
	}
	if len(le.members) > 0 {
		l.mustHoldInvariants()
		return nil, nil
	}
	events := append(l.free(le), l.promote()...)
	l.pruneOverrides()
	l.mustHoldInvariants()
	return events, nil
}

func (l *Ledger) free(le *lease) []Event {
	delete(l.leases, le.id)
	delete(l.tokens, le.token)
	l.usedMilliCores -= le.milliCores
	l.usedMemory -= le.memory
	for _, c := range le.claims {
		l.dropHold(c.key, le.id)
	}
	if le.burstCores {
		l.restoredBurstLimit = 0
	}
	ev := l.newEvent(EventReleased, le.requestID)
	ev.Lease = le.id
	return append([]Event{ev}, l.orphan(le)...)
}

// safety: sorted, so a cascade reaches the same dependents in the same order on every daemon.
func (l *Ledger) orphan(le *lease) []Event {
	var events []Event
	for _, dep := range sortedKeys(le.dependents) {
		if own, ok := l.leases[l.memberOf[dep]]; ok {
			if own.orphaned == nil {
				own.orphaned = map[string]struct{}{}
			}
			own.orphaned[dep] = struct{}{}
		}
		ev := l.newEvent(EventOrphaned, dep)
		ev.Lease = le.id
		events = append(events, ev)
	}
	return events
}

// Orphaned reports whether memberID, an attached run, was cancelled because a
// lease it depended on ended or was evicted; see [Ledger.Depend].
func (l *Ledger) Orphaned(memberID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	le, ok := l.leases[l.memberOf[memberID]]
	if !ok {
		return false
	}
	_, orphaned := le.orphaned[memberID]
	return orphaned
}

// Depend records memberID, an attached run, as a dependent of each of leases:
// when one is released or evicted, an [EventOrphaned] names memberID so its
// holder is told to end. An attached child depends on every lease whose
// concurrency groups it was handed, and on the lease it joined.
func (l *Ledger) Depend(memberID string, leases []LeaseID) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.memberOf[memberID]; !ok {
		return fmt.Errorf("%w: %q", errUnknownMember, memberID)
	}
	for _, id := range leases {
		le, ok := l.leases[id]
		if !ok {
			return fmt.Errorf("%w: %s", errUnknownLease, id)
		}
		if le.dependents == nil {
			le.dependents = map[string]struct{}{}
		}
		le.dependents[memberID] = struct{}{}
	}
	l.mustHoldInvariants()
	return nil
}

func (l *Ledger) Reattach(token string) (LeaseID, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	id, ok := l.tokens[token]
	if !ok {
		return "", errUnknownToken
	}
	return id, nil
}

func (l *Ledger) LeaseByID(id LeaseID) (Lease, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	le, ok := l.leases[id]
	if !ok {
		return Lease{}, false
	}
	return Lease{ID: le.id, Token: le.token}, true
}

func (l *Ledger) SetHeadroom(cores float64, memoryBytes uint64) ([]Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	mc, err := toMilliCores(cores)
	if err != nil {
		return nil, fmt.Errorf("%w: cores %v", errInvalidHeadroom, cores)
	}
	l.headroomMilliCores = mc
	l.headroomMemory = memoryBytes
	events := l.promote()
	l.mustHoldInvariants()
	return events, nil
}

// ResizeTotals sets the capacity the ledger admits against and returns the
// events for waiters the new totals let in. It refuses a total below the
// resources already granted, beyond what soft or burst overcommit allows, or
// below what any queued request asks for.
//
// It first removes the waiters named in withdrawn, without granting anything
// in between, so a caller retiring several waiters at once never promotes one
// of them on capacity another frees. A refused resize removes none of them.
func (l *Ledger) ResizeTotals(cores float64, memoryBytes uint64, withdrawn ...string) ([]Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	mc, err := toMilliCores(cores)
	if err != nil {
		return nil, fmt.Errorf("%w: cores %v", errInvalidResize, cores)
	}
	if l.usedMilliCores > mc && !l.softCoreOvercommit() && !l.burstCoreOvercommitAt(mc) {
		return nil, fmt.Errorf("%w: granted cores %d exceed total %d", errInvalidResize, l.usedMilliCores, mc)
	}
	if l.usedMemory > memoryBytes {
		return nil, fmt.Errorf("%w: granted memory %d exceeds total %d", errInvalidResize, l.usedMemory, memoryBytes)
	}
	withdraw := func(w *waiter) bool { return slices.Contains(withdrawn, w.spec.id) }
	for _, w := range l.waiters {
		if withdraw(w) {
			continue
		}
		if w.spec.milliCores > mc {
			return nil, fmt.Errorf("%w: waiter %q cores %d exceed total %d", errInvalidResize, w.spec.id, w.spec.milliCores, mc)
		}
		if w.spec.memory > memoryBytes {
			return nil, fmt.Errorf("%w: waiter %q memory %d exceeds total %d", errInvalidResize, w.spec.id, w.spec.memory, memoryBytes)
		}
	}

	queued := len(l.waiters)
	l.waiters = slices.DeleteFunc(l.waiters, withdraw)
	removed := len(l.waiters) < queued
	l.totalMilliCores = mc
	l.totalMemory = memoryBytes
	l.headroomMilliCores = min(l.headroomMilliCores, mc)
	l.headroomMemory = min(l.headroomMemory, memoryBytes)
	// safety: headroom can already exceed the old total, so a larger total
	// alone can make a waiter fit.
	events := l.promote()
	if removed {
		l.pruneOverrides()
	}
	l.mustHoldInvariants()
	return events, nil
}

func (l *Ledger) normalize(req Request) (spec, error) {
	if req.ID == "" {
		return spec{}, fmt.Errorf("%w: empty request id", ErrInvalidRequest)
	}
	mc, err := toMilliCores(req.Cores)
	if err != nil {
		return spec{}, err
	}
	s := spec{
		id:            req.ID,
		ownerID:       req.OwnerID,
		priority:      req.Priority,
		class:         normalizeClass(req.Class),
		expectedP99MS: max(req.ExpectedP99MS, 0),
		rank:          max(req.Rank, 0),
		burstCores:    req.BurstCores,
		milliCores:    mc,
		softCores:     req.SoftCores,
		strictCores:   req.StrictCores,
		memory:        req.MemoryBytes,
	}
	seen := make(map[string]bool, len(req.Semaphores))
	for _, c := range req.Semaphores {
		nc, err := normalizeClaim(c.Key, c.Capacity, c.Cost, c.Policy)
		if err != nil {
			return spec{}, err
		}
		if seen[nc.key] {
			return spec{}, fmt.Errorf("%w: duplicate semaphore key %q", ErrInvalidRequest, nc.key)
		}
		seen[nc.key] = true
		s.claims = append(s.claims, nc)
	}
	if s.milliCores > l.totalMilliCores {
		if s.strictCores {
			return spec{}, fmt.Errorf("%w: needs %s cores, this machine has %s",
				ErrNeverAdmissible, trimCores(s.milliCores), trimCores(l.totalMilliCores))
		}
		s.milliCores = l.totalMilliCores
	}
	if s.memory > l.totalMemory {
		return spec{}, fmt.Errorf("%w: needs %s of memory, this machine has %s",
			ErrNeverAdmissible, gibibytes(s.memory), gibibytes(l.totalMemory))
	}
	l.applyPriorityOverride(&s)
	return s, nil
}

// SchedulingRunID groups node holders by run. An opaque standalone holder keeps its own rank.
func SchedulingRunID(holder wingwire.HolderRef) string {
	return cmp.Or(string(holder.RunID()), string(holder))
}

func (l *Ledger) ownerAdmissionRank(ownerID string) uint64 {
	leaseID, ok := l.memberOf[ownerID]
	if !ok {
		return 0
	}
	return l.leases[leaseID].admit
}

// SetPriority re-ranks every participant of runID -- the run itself and
// any node admitting under it -- and records the rank so a participant
// admitting later lands at it too rather than at the priority its plan
// carried. changed counts the waiters whose rank actually moved; a raise
// that frees a waiter to run is granted before this returns.
func (l *Ledger) SetPriority(runID string, priority int) (int, []Event) {
	return l.setPriority(runID, priority, false)
}

// RetainRunPriority keeps an override until its controller confirms the run has stopped.
func (l *Ledger) RetainRunPriority(runID string, priority int) (int, []Event) {
	return l.setPriority(runID, priority, true)
}

func (l *Ledger) setPriority(runID string, priority int, retain bool) (changed int, events []Event) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if runID == "" {
		return 0, nil
	}
	if retain {
		if l.retainedPriorities == nil {
			l.retainedPriorities = make(map[string]bool)
		}
		l.retainedPriorities[runID] = true
	}
	l.priorityOverrides[runID] = priority
	for _, w := range l.waiters {
		if !specBelongsToRun(w.spec, runID) {
			continue
		}
		want, ok := l.overrideForSpec(w.spec)
		if !ok || w.spec.priority == want {
			continue
		}
		w.spec.priority = want
		changed++
		ev := l.newEvent(EventReprioritized, w.spec.id)
		ev.Priority = want
		events = append(events, ev)
	}
	if changed > 0 {
		l.sortWaiters()
		events = append(events, l.promote()...)
	}
	l.mustHoldInvariants()
	return changed, events
}

// EffectivePriority reports the rank a request for id under ownerID is
// admitted at: a recorded override for the participant, else one for its
// owning run, else the priority the caller carried.
func (l *Ledger) EffectivePriority(id, ownerID string, carried int) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	if p, ok := l.overrideForSpec(spec{id: id, ownerID: ownerID}); ok {
		return p
	}
	return carried
}

func specBelongsToRun(s spec, runID string) bool {
	return s.id == runID || s.ownerID == runID || string(wingwire.HolderRef(s.id).RunID()) == runID
}

func (l *Ledger) overrideForSpec(s spec) (int, bool) {
	if p, ok := l.priorityOverrides[s.id]; ok {
		return p, true
	}
	if p, ok := l.priorityOverrides[string(wingwire.HolderRef(s.id).RunID())]; ok {
		return p, true
	}
	if s.ownerID != "" {
		if p, ok := l.priorityOverrides[s.ownerID]; ok {
			return p, true
		}
	}
	return 0, false
}

func (l *Ledger) applyPriorityOverride(s *spec) {
	if p, ok := l.overrideForSpec(*s); ok {
		s.priority = p
	}
}

// RetainedRunIDs lists runs whose priority outlives their active tickets.
func (l *Ledger) RetainedRunIDs() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Collect(maps.Keys(l.retainedPriorities))
}

// ForgetRunPriority releases the retained override for a terminal run.
func (l *Ledger) ForgetRunPriority(runID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.retainedPriorities[runID] {
		return false
	}
	delete(l.retainedPriorities, runID)
	delete(l.priorityOverrides, runID)
	return true
}

func (l *Ledger) pruneOverrides() {
	// safety: an override outliving its run re-ranks a later run that reuses the id
	for runID := range l.priorityOverrides {
		if l.retainedPriorities[runID] || l.runPresent(runID) {
			continue
		}
		delete(l.priorityOverrides, runID)
	}
}

func (l *Ledger) runPresent(runID string) bool {
	for _, w := range l.waiters {
		if specBelongsToRun(w.spec, runID) {
			return true
		}
	}
	for _, le := range l.leases {
		if specBelongsToRun(spec{id: le.requestID, ownerID: le.ownerID}, runID) {
			return true
		}
		if _, member := le.members[runID]; member {
			return true
		}
	}
	return false
}

// ProvesOwner reports whether token belongs to a lease ownerID holds, either
// as the lease's own request or as a member attached to it. An attached member
// is handed the lease's token verbatim, so membership is the only proof it can
// present.
func (l *Ledger) ProvesOwner(token, ownerID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	leaseID, ok := l.tokens[token]
	if !ok {
		return false
	}
	proof := l.leases[leaseID]
	if _, joined := proof.members[ownerID]; joined {
		return true
	}
	canonicalOwnerID := proof.ownerID
	if canonicalOwnerID == "" {
		canonicalOwnerID = proof.requestID
	}
	return canonicalOwnerID == ownerID
}

func trimCores(milli int64) string {
	return strconv.FormatFloat(float64(milli)/1000.0, 'f', -1, 64)
}

func gibibytes(b uint64) string {
	return strconv.FormatFloat(math.Round(float64(b)/float64(1<<30)*10)/10, 'f', -1, 64) + "GiB"
}

func normalizeClaim(key string, capacity, cost int, policy Policy) (claim, error) {
	if key == "" {
		return claim{}, fmt.Errorf("%w: empty semaphore key", ErrInvalidRequest)
	}
	if capacity < 1 {
		return claim{}, fmt.Errorf("%w: semaphore %q capacity %d, must be at least 1", ErrInvalidRequest, key, capacity)
	}
	if cost < 0 {
		return claim{}, fmt.Errorf("%w: semaphore %q cost %d, must be non-negative", ErrInvalidRequest, key, cost)
	}
	if policy == "" {
		policy = PolicyQueue
	}
	switch policy {
	case PolicyQueue, policyFail, policySkip, PolicyCancelOthers:
	default:
		return claim{}, fmt.Errorf("%w: semaphore %q policy %q", ErrInvalidRequest, key, policy)
	}
	if cost > capacity {
		return claim{}, fmt.Errorf("%w: semaphore %q cost %d exceeds capacity %d", ErrNeverAdmissible, key, cost, capacity)
	}
	return claim{key: key, capacity: capacity, cost: cost, policy: policy}, nil
}

func (l *Ledger) checkFreshID(id string) error {
	if _, ok := l.memberOf[id]; ok {
		return fmt.Errorf("%w: %q", ErrDuplicateID, id)
	}
	for _, w := range l.waiters {
		if w.spec.id == id {
			return fmt.Errorf("%w: %q", ErrDuplicateID, id)
		}
	}
	return nil
}

func (s spec) fifoResources() []resource {
	var rs []resource
	if s.milliCores > 0 {
		rs = append(rs, resourceCores)
	}
	if s.memory > 0 {
		rs = append(rs, resourceMemory)
	}
	for _, c := range s.claims {
		if c.policy != PolicyCancelOthers {
			rs = append(rs, semResource(c.key))
		}
	}
	return rs
}

func (l *Ledger) fifoBlocked(s spec) bool {
	_, blocked := l.scanWaiters(false, s)
	return anyIn(blocked, s.fifoResources())
}

func (l *Ledger) scanWaiters(findFit bool, arrival spec) (int, map[resource]bool) {
	blocked := map[resource]bool{}
	reserved := newReservations()
	for i, w := range l.waiters {
		if arrival.id != "" && !l.waiterPrecedesSpec(w, arrival) {
			break
		}
		rs := w.spec.fifoResources()
		if reserved.violatedBy(w.spec) {
			// safety: a waiter held back by an older head's reservation reserves in turn rather than
			// blocking, so work small enough to delay neither still starts
			l.reserve(reserved, w)
			continue
		}
		if anyIn(blocked, rs) {
			markAll(blocked, rs)
			continue
		}
		if l.fits(w.spec) {
			if findFit {
				return i, blocked
			}
			markAll(blocked, rs)
			continue
		}
		l.reserve(reserved, w)
		for _, r := range rs {
			if l.starvedByYounger(w.spec, r) {
				blocked[r] = true
			}
		}
	}
	if arrival.id != "" && reserved.violatedBy(arrival) {
		markAll(blocked, arrival.fifoResources())
	}
	return -1, blocked
}

// perf: every queued head that does not fit reserves, so the least room per resource is kept once per scan
// rather than rechecked head by head; only heads with delay budget left are kept apart.
type reservations struct {
	all      map[resource]int64
	strict   map[resource]int64
	flexible []flexibleReservation
}

type flexibleReservation struct {
	slackMS   int64
	remaining map[resource]int64
}

func newReservations() *reservations {
	return &reservations{all: map[resource]int64{}, strict: map[resource]int64{}}
}

func (l *Ledger) reserve(reserved *reservations, w *waiter) {
	remaining := map[resource]int64{}
	for _, r := range w.spec.fifoResources() {
		limits, ok := l.resourceCapacity(w.spec, r)
		if !ok {
			continue
		}
		used, _ := specResourceCost(w.spec, r)
		for _, le := range l.leases {
			if le.admit <= w.spec.admit || leaseConflictsWithWaiter(le, w.spec) {
				continue
			}
			cost, _ := leaseResourceCost(le, r)
			used += cost
		}
		// safety: judged against the capacity the host offers now, so steady external load cannot let a
		// stream of younger work hold the head out; a head larger than that waits for the idle floor
		remaining[r] = limits.now - used
	}
	// safety: a memory request above what the host offers starts only on an idle machine, so younger work waits
	// for its cores; work without a memory request would otherwise keep the machine busy forever
	if w.spec.memory > min(l.totalMemory, l.headroomMemory) {
		remaining[resourceCores] = 0
	}
	keepLeast(reserved.all, remaining)
	budget := l.scheduling.backfillDelayMS(w.spec.class)
	if slack := budget - w.backfillDelayMS; budget > 0 && slack > 0 {
		reserved.flexible = append(reserved.flexible, flexibleReservation{slackMS: slack, remaining: remaining})
		return
	}
	keepLeast(reserved.strict, remaining)
}

func keepLeast(into, from map[resource]int64) {
	for r, room := range from {
		if prior, ok := into[r]; !ok || room < prior {
			into[r] = room
		}
	}
}

func (r *reservations) violatedBy(candidate spec) bool {
	if candidate.expectedP99MS <= 0 {
		return overruns(candidate, r.all)
	}
	if overruns(candidate, r.strict) {
		return true
	}
	for _, f := range r.flexible {
		if candidate.expectedP99MS > f.slackMS && overruns(candidate, f.remaining) {
			return true
		}
	}
	return false
}

func overruns(candidate spec, remaining map[resource]int64) bool {
	for r, room := range remaining {
		if cost, ok := specResourceCost(candidate, r); ok && cost > 0 && cost > room {
			return true
		}
	}
	return false
}

func specResourceCost(s spec, r resource) (int64, bool) {
	switch r {
	case resourceCores:
		return s.milliCores, s.milliCores > 0
	case resourceMemory:
		return int64(s.memory), s.memory > 0
	default:
		c, ok := s.claim(semKeyOf(r))
		return int64(c.cost), ok && c.policy != PolicyCancelOthers
	}
}

func leaseResourceCost(le *lease, r resource) (int64, bool) {
	switch r {
	case resourceCores:
		return le.milliCores, le.milliCores > 0
	case resourceMemory:
		return int64(le.memory), le.memory > 0
	default:
		key := semKeyOf(r)
		for _, c := range le.claims {
			if c.key == key && c.policy != PolicyCancelOthers {
				return int64(c.cost), true
			}
		}
		return 0, false
	}
}

func leaseConflictsWithWaiter(le *lease, w spec) bool {
	for _, wc := range w.claims {
		if wc.policy == PolicyCancelOthers || wc.cost == 0 {
			continue
		}
		for _, lc := range le.claims {
			if lc.key == wc.key && lc.policy != PolicyCancelOthers && lc.cost > 0 && lc.cost+wc.cost > wc.capacity {
				return true
			}
		}
	}
	return false
}

func (l *Ledger) recordFreshBackfill(s spec) []Event {
	var events []Event
	for _, w := range l.waiters {
		if !l.waiterPrecedesSpec(w, s) {
			break
		}
		if !l.fits(w.spec) && specsCompete(w.spec, s) {
			w.backfillCount++
			w.backfillDelayMS += max(s.expectedP99MS, 0)
			ev := l.newEvent(EventBackfilled, w.spec.id)
			ev.BypassedBy = s.id
			ev.BackfillCount = w.backfillCount
			ev.BackfillDelayMS = w.backfillDelayMS
			events = append(events, ev)
		}
	}
	return events
}

func (l *Ledger) recordQueuedBackfill(index int) []Event {
	var events []Event
	s := l.waiters[index].spec
	for i := 0; i < index; i++ {
		w := l.waiters[i]
		if !l.fits(w.spec) && specsCompete(w.spec, s) {
			w.backfillCount++
			w.backfillDelayMS += max(s.expectedP99MS, 0)
			ev := l.newEvent(EventBackfilled, w.spec.id)
			ev.BypassedBy = s.id
			ev.BackfillCount = w.backfillCount
			ev.BackfillDelayMS = w.backfillDelayMS
			events = append(events, ev)
		}
	}
	return events
}

func specsCompete(a, b spec) bool {
	if a.milliCores > 0 && b.milliCores > 0 {
		return true
	}
	if a.memory > 0 && b.memory > 0 {
		return true
	}
	for _, ac := range a.claims {
		if ac.policy == PolicyCancelOthers || ac.cost == 0 {
			continue
		}
		for _, bc := range b.claims {
			if bc.policy != PolicyCancelOthers && bc.cost > 0 && ac.key == bc.key {
				return true
			}
		}
	}
	return false
}

func (l *Ledger) starvedByYounger(w spec, r resource) bool {
	demand, used, usedOlder, capacity, ok := l.resourceBudget(w, r)
	if !ok {
		return false
	}
	return !fitsCost(used, demand, capacity) && fitsCost(usedOlder, demand, capacity)
}

func (l *Ledger) resourceBudget(w spec, r resource) (demand, used, usedOlder, capacity int64, ok bool) {
	limits, ok := l.resourceCapacity(w, r)
	if !ok {
		return 0, 0, 0, 0, false
	}
	capacity = limits.now
	demand, _ = specResourceCost(w, r)
	switch r {
	case resourceCores:
		used = l.usedMilliCores
		for _, le := range l.leases {
			if le.admit <= w.admit {
				usedOlder += le.milliCores
			}
		}
	case resourceMemory:
		used = int64(l.usedMemory)
		for _, le := range l.leases {
			if le.admit <= w.admit {
				usedOlder += int64(le.memory)
			}
		}
	default:
		if sem := l.sems[semKeyOf(r)]; sem != nil {
			for _, h := range sem.holds {
				if h.superseded {
					continue
				}
				used += int64(h.cost)
				if le, live := l.leases[h.lease]; live && le.admit <= w.admit {
					usedOlder += int64(h.cost)
				}
			}
		}
	}
	return demand, used, usedOlder, capacity, true
}

type capacityLimits struct {
	now int64
}

func (l *Ledger) resourceCapacity(w spec, r resource) (capacityLimits, bool) {
	switch r {
	case resourceCores:
		return capacityLimits{now: min(l.totalMilliCores, l.headroomMilliCores)}, true
	case resourceMemory:
		return capacityLimits{now: int64(min(l.totalMemory, l.headroomMemory))}, true
	default:
		key := semKeyOf(r)
		c, found := w.claim(key)
		if !found || c.policy == PolicyCancelOthers {
			return capacityLimits{}, false
		}
		effective := int64(l.semEffectiveCapacity(key, c.capacity))
		return capacityLimits{now: effective}, true
	}
}

func fitsCost(used, cost, capacity int64) bool {
	return used <= capacity && cost <= capacity-used
}

func semKeyOf(r resource) string { return strings.TrimPrefix(string(r), "semaphore:") }

func (s spec) claim(key string) (claim, bool) {
	for _, c := range s.claims {
		if c.key == key {
			return c, true
		}
	}
	return claim{}, false
}

func (l *Ledger) fifoBlockedOnKey(key string) bool {
	mine := map[resource]bool{semResource(key): true}
	for _, w := range l.waiters {
		if touchesAny(w.spec, mine) {
			return true
		}
	}
	return false
}

func (l *Ledger) queuePosition(s spec) int {
	mine := resourceSet(s.fifoResources())
	n := 0
	for _, w := range l.waiters {
		if w.spec.id == s.id {
			break
		}
		if touchesAny(w.spec, mine) {
			n++
		}
	}
	return n
}

func resourceSet(rs []resource) map[resource]bool {
	set := make(map[resource]bool, len(rs))
	for _, r := range rs {
		set[r] = true
	}
	return set
}

func touchesAny(s spec, set map[resource]bool) bool {
	for _, r := range s.fifoResources() {
		if set[r] {
			return true
		}
	}
	return false
}

func (l *Ledger) availableHost() grantRoom {
	memory := min(l.totalMemory, l.headroomMemory)
	return grantRoom{
		MilliCores:  max(0, min(l.totalMilliCores, l.headroomMilliCores)-l.usedMilliCores),
		MemoryBytes: memory - min(memory, l.usedMemory),
	}
}

func (l *Ledger) hostFits(s spec) bool {
	if l.resourcesIdle() {
		return true
	}
	effMemory := min(l.totalMemory, l.headroomMemory)
	effCores := min(l.totalMilliCores, l.headroomMilliCores)
	coresOK := s.milliCores == 0 ||
		(l.usedMilliCores <= effCores && s.milliCores <= effCores-l.usedMilliCores)
	if s.softCores {
		coresOK = l.coresFitSoft(s)
	}
	if !coresOK && s.burstCores {
		coresOK = l.coresFitBurst(s)
	}
	memoryOK := s.memory == 0 || (l.usedMemory <= effMemory && s.memory <= effMemory-l.usedMemory)
	return coresOK && memoryOK
}

func (l *Ledger) coresFitBurst(s spec) bool {
	limit, err := toMilliCores(l.scheduling.Burst.MaxCores)
	if err != nil || limit <= 0 || s.milliCores > limit || l.usedMilliCores > l.totalMilliCores ||
		l.usedMilliCores+s.milliCores > l.totalMilliCores+limit {
		return false
	}
	for _, lease := range l.leases {
		if lease.burstCores {
			return false
		}
	}
	return true
}

func (l *Ledger) resourcesIdle() bool {
	if l.usedMilliCores != 0 || l.usedMemory != 0 {
		return false
	}
	for _, sem := range l.sems {
		for _, hold := range sem.holds {
			if !hold.superseded && hold.cost > 0 {
				return false
			}
		}
	}
	return true
}

func (l *Ledger) coresFitSoft(s spec) bool {
	return SoftCoresFit(s.milliCores, l.usedMilliCores, l.totalMilliCores, l.headroomMilliCores)
}

// SoftCoresFit applies CPU backpressure to a request measured in millicores.
func SoftCoresFit(cost, used, total, headroom int64) bool {
	if cost == 0 {
		return true
	}
	if used == 0 {
		effCores := min(total, headroom)
		return fitsCost(0, cost, effCores)
	}
	if used >= total {
		return false
	}
	effCores := min(total, headroom)
	return used <= effCores
}

func (l *Ledger) semUsed(key string) int {
	sem := l.sems[key]
	if sem == nil {
		return 0
	}
	used := 0
	for _, h := range sem.holds {
		if !h.superseded {
			used += h.cost
		}
	}
	return used
}

func (l *Ledger) semEffectiveCapacity(key string, incoming int) int {
	eff := 0
	sem := l.sems[key]
	if sem != nil {
		for _, h := range sem.holds {
			if !h.superseded && (eff == 0 || h.capacity < eff) {
				eff = h.capacity
			}
		}
	}
	if incoming > 0 && (eff == 0 || incoming < eff) {
		eff = incoming
	}
	if eff > 0 {
		return eff
	}
	if sem != nil && sem.lastCapacity > 0 {
		return sem.lastCapacity
	}
	return 1
}

func (l *Ledger) semBudgetFits(c claim) bool {
	used := l.semUsed(c.key)
	eff := l.semEffectiveCapacity(c.key, c.capacity)
	return used <= eff && c.cost <= eff-used
}

func (l *Ledger) claimFits(c claim) bool {
	if c.policy == PolicyCancelOthers {
		return true
	}
	return l.semBudgetFits(c)
}

func (l *Ledger) fits(s spec) bool {
	if !l.hostFits(s) {
		return false
	}
	for _, c := range s.claims {
		if !l.claimFits(c) {
			return false
		}
	}
	return true
}

func (l *Ledger) grant(s spec, kind EventKind) (Lease, []LeaseID, []Event) {
	normal := s
	normal.burstCores = false
	usedBurst := s.burstCores && !l.hostFits(normal)
	l.leaseSeq++
	id := LeaseID(fmt.Sprintf("lease-%d", l.leaseSeq))
	token := l.mintToken()
	var events []Event
	var evicted []LeaseID
	for _, c := range s.claims {
		victims, evictEvents := l.evictForClaim(c, id)
		evicted = append(evicted, victims...)
		events = append(events, evictEvents...)
		sem := l.sems[c.key]
		if sem == nil {
			sem = &semaphore{}
			l.sems[c.key] = sem
		}
		sem.lastCapacity = c.capacity
		sem.holds = append(sem.holds, &hold{lease: id, cost: c.cost, capacity: c.capacity})
	}
	before := l.availableHost()
	l.usedMilliCores += s.milliCores
	l.usedMemory += s.memory
	l.leases[id] = &lease{
		seq:         l.leaseSeq,
		admit:       s.admit,
		ownerID:     s.ownerID,
		ownerAdmit:  s.ownerAdmit,
		id:          id,
		token:       token,
		requestID:   s.id,
		milliCores:  s.milliCores,
		softCores:   s.softCores,
		strictCores: s.strictCores,
		burstCores:  usedBurst,
		memory:      s.memory,
		claims:      s.claims,
		members:     map[string]struct{}{s.id: {}},
		parents:     map[string]string{},
	}
	l.tokens[token] = id
	l.memberOf[s.id] = id
	ev := l.newEvent(kind, s.id)
	ev.Capacity = &GrantCapacity{
		Before: before, After: l.availableHost(),
		BudgetMilliCores: l.totalMilliCores, HeadroomMilliCores: l.headroomMilliCores, ChargeMilliCores: s.milliCores,
	}
	ev.Lease = id
	events = append(events, ev)
	return Lease{ID: id, Token: token}, evicted, events
}

func (l *Ledger) evictForClaim(c claim, by LeaseID) ([]LeaseID, []Event) {
	if c.policy != PolicyCancelOthers {
		return nil, nil
	}
	var victims []LeaseID
	var events []Event
	for !l.semBudgetFits(c) {
		h := l.oldestLiveHold(c.key)
		if h == nil {
			panic(fmt.Sprintf("admission: semaphore %q cannot fit cost %d after evicting every holder", c.key, c.cost))
		}
		h.superseded = true
		h.supersededBy = by
		ev := l.newEvent(EventEvicted, l.leases[h.lease].requestID)
		ev.Lease = h.lease
		ev.Key = c.key
		ev.SupersededBy = by
		victims = append(victims, h.lease)
		events = append(append(events, ev), l.orphan(l.leases[h.lease])...)
	}
	return victims, events
}

func (l *Ledger) oldestLiveHold(key string) *hold {
	sem := l.sems[key]
	if sem == nil {
		return nil
	}
	for _, h := range sem.holds {
		if !h.superseded {
			return h
		}
	}
	return nil
}

func (l *Ledger) dropHold(key string, id LeaseID) {
	sem := l.sems[key]
	if sem == nil {
		return
	}
	var kept []*hold
	for _, h := range sem.holds {
		if h.lease != id {
			kept = append(kept, h)
		}
	}
	sem.holds = kept
	if len(sem.holds) == 0 {
		delete(l.sems, key)
	}
}

func (l *Ledger) promote() []Event {
	var events []Event
	for {
		i := l.nextPromotable()
		if i < 0 {
			return events
		}
		w := l.waiters[i]
		events = append(events, l.recordQueuedBackfill(i)...)
		l.waiters = append(l.waiters[:i], l.waiters[i+1:]...)
		_, _, grantEvents := l.grant(w.spec, EventPromoted)
		events = append(events, grantEvents...)
	}
}

func (l *Ledger) nextPromotable() int {
	i, _ := l.scanWaiters(true, spec{})
	return i
}

// safety: only exchange positions held by one run at the same priority and class.
// Each position carries its age. Overdue waiters keep their protected turn.
func (l *Ledger) rankWaiters(arrived *waiter) bool {
	s := arrived.spec
	run := SchedulingRunID(wingwire.HolderRef(s.id))
	var group []*waiter
	for _, w := range l.waiters {
		if w.spec.rank > 0 && w.yielded < critpath.MaxBypass && !l.overdue(w.spec) &&
			w.spec.priority == s.priority && w.spec.class == s.class && w.spec.ownerID == s.ownerID &&
			SchedulingRunID(wingwire.HolderRef(w.spec.id)) == run {
			group = append(group, w)
		}
	}
	if len(group) == 0 {
		return false
	}
	group = append(group, arrived)
	slices.SortFunc(group, func(a, b *waiter) int { return cmp.Compare(a.spec.admit, b.spec.admit) })
	type position struct{ admit, arrival uint64 }
	held := make([]position, len(group))
	for i, w := range group {
		held[i] = position{w.spec.admit, w.arrival}
	}
	slices.SortStableFunc(group, func(a, b *waiter) int { return cmp.Compare(b.spec.rank, a.spec.rank) })
	moved := false
	for i, w := range group {
		if held[i].admit > w.spec.admit {
			w.yielded++
			moved = true
		}
		if w.spec.ownerAdmit == w.spec.admit {
			w.spec.ownerAdmit = held[i].admit
		}
		w.spec.admit, w.arrival = held[i].admit, held[i].arrival
	}
	return moved
}

func (l *Ledger) sortWaiters() {
	sort.SliceStable(l.waiters, func(i, j int) bool { return l.waiterLess(l.waiters[i], l.waiters[j]) })
}

func (l *Ledger) waiterPrecedesSpec(w *waiter, s spec) bool {
	return l.compareOrder(w.spec, s) <= 0
}

func (l *Ledger) waiterLess(a, b *waiter) bool {
	if order := l.compareOrder(a.spec, b.spec); order != 0 {
		return order < 0
	}
	return a.arrival < b.arrival
}

// safety: fresh admissions and queue promotions must agree on which waiting jobs they can pass.
func (l *Ledger) compareOrder(a, b spec) int {
	aDue, bDue := l.overdue(a), l.overdue(b)
	switch {
	case aDue && bDue:
		return cmp.Compare(a.admit, b.admit)
	case aDue:
		return -1
	case bDue:
		return 1
	}
	if order := cmp.Compare(b.priority, a.priority); order != 0 {
		return order
	}
	if l.agingEnabled() {
		if order := cmp.Compare(l.classScore(b), l.classScore(a)); order != 0 {
			return order
		}
		if l.scheduling.PreferEarlierRun && a.runArrival != b.runArrival {
			return cmp.Compare(a.runArrival, b.runArrival)
		}
	}
	return cmp.Compare(a.admit, b.admit)
}

func (l *Ledger) overdue(s spec) bool {
	after := l.scheduling.PriorityAgingAfter
	return after != 0 && l.admitSeq >= s.admit && l.admitSeq-s.admit >= after
}

func (l *Ledger) agingEnabled() bool {
	return l.scheduling.AgingEvery != 0 && l.scheduling.ClassWeight != nil
}

func (l *Ledger) classScore(s spec) int {
	if !l.agingEnabled() {
		return 0
	}
	age := uint64(0)
	if l.admitSeq > s.admit {
		age = l.admitSeq - s.admit
	}
	return l.scheduling.ClassWeight[normalizeClass(s.class)] + int(age/l.scheduling.AgingEvery)
}

func anyIn(set map[resource]bool, rs []resource) bool {
	for _, r := range rs {
		if set[r] {
			return true
		}
	}
	return false
}

func markAll(set map[resource]bool, rs []resource) {
	for _, r := range rs {
		set[r] = true
	}
}

func (l *Ledger) mintToken() string {
	for range 100 {
		t := l.tokenGen()
		if t == "" {
			panic("admission: token generator returned an empty token")
		}
		if _, taken := l.tokens[t]; !taken {
			return t
		}
	}
	panic("admission: token generator returned 100 duplicate tokens")
}

func (l *Ledger) newEvent(kind EventKind, requestID string) Event {
	l.eventSeq++
	return Event{Seq: l.eventSeq, Kind: kind, RequestID: requestID}
}
