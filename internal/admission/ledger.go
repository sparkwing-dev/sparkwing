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
	leases             map[LeaseID]*lease
	tokens             map[string]LeaseID
	leaseOf            map[string]LeaseID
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
		leases:             map[LeaseID]*lease{},
		tokens:             map[string]LeaseID{},
		leaseOf:            map[string]LeaseID{},
		priorityOverrides:  map[string]int{},
		tokenGen:           gen,
		scheduling:         cfg.Scheduling.orAuto(),
	}, nil
}

// SetSchedulingPolicy reorders the queue under policy without disturbing leases
// or already-spent delay budgets. It grants nothing, so a waiter the new order
// lets in starts at the caller's next [Ledger.CancelWaiter] or [Ledger.ResizeTotals].
func (l *Ledger) SetSchedulingPolicy(policy SchedulingPolicy) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.scheduling = policy.orAuto()
	l.sortWaiters()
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
	l.admitSeq++
	s.admit = l.admitSeq
	l.sortWaiters()
	if !l.fifoBlocked(s) && l.fits(s) {
		backfillEvents := l.recordFreshBackfill(s)
		grantedLease, events := l.grant(s, EventGranted)
		events = append(backfillEvents, events...)
		events = append(events, l.promote()...)
		l.mustHoldInvariants()
		return Decision{Kind: DecisionGranted, Lease: grantedLease}, events, nil
	}
	return l.queueRequest(s)
}

func (l *Ledger) queueRequest(s spec) (Decision, []Event, error) {
	l.arrivalSeq++
	arrived := &waiter{arrival: l.arrivalSeq, spec: s}
	if s.rank > 0 {
		l.rankWaiters(arrived)
	}
	l.waiters = append(l.waiters, arrived)
	l.sortWaiters()
	ev := l.newEvent(EventQueued, s.id)
	ev.Position = l.queuePosition(arrived.spec)
	// safety: aging or reordering can put a fitting waiter at the head even without a capacity change.
	events := append([]Event{ev}, l.promote()...)
	l.mustHoldInvariants()
	if leaseID, granted := l.leaseOf[s.id]; granted {
		le := l.leases[leaseID]
		return Decision{Kind: DecisionGranted, Lease: Lease{ID: le.id, Token: le.token}}, events, nil
	}

	return Decision{Kind: DecisionQueued, Position: ev.Position}, events, nil
}

// CancelWaiter removes any named waiters and then promotes whatever now fits,
// so cancelling several at once never grants one of them on capacity another
// frees.
func (l *Ledger) CancelWaiter(ids ...string) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()

	queued := len(l.waiters)
	l.waiters = slices.DeleteFunc(l.waiters, func(w *waiter) bool { return slices.Contains(ids, w.spec.id) })
	events := l.promote()
	if len(l.waiters) < queued {
		l.pruneOverrides()
	}
	l.mustHoldInvariants()
	return events
}

// Release ends a lease and promotes whatever its capacity now admits.
func (l *Ledger) Release(id LeaseID) ([]Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	le, ok := l.leases[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", errUnknownLease, id)
	}
	events := append([]Event{l.free(le)}, l.promote()...)
	l.pruneOverrides()
	l.mustHoldInvariants()
	return events, nil
}

func (l *Ledger) free(le *lease) Event {
	delete(l.leases, le.id)
	delete(l.tokens, le.token)
	delete(l.leaseOf, le.requestID)
	l.usedMilliCores -= le.milliCores
	l.usedMemory -= le.memory
	if le.burstCores {
		l.restoredBurstLimit = 0
	}
	ev := l.newEvent(EventReleased, le.requestID)
	ev.Lease = le.id
	return ev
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
	leaseID, ok := l.leaseOf[ownerID]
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
	}
	return false
}

// ProvesOwner reports whether token belongs to a lease ownerID holds, either
// as the lease's own request or as the owner it was admitted under.
func (l *Ledger) ProvesOwner(token, ownerID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	leaseID, ok := l.tokens[token]
	if !ok {
		return false
	}
	proof := l.leases[leaseID]
	return ownerID == proof.requestID || ownerID == cmp.Or(proof.ownerID, proof.requestID)
}

func trimCores(milli int64) string {
	return strconv.FormatFloat(float64(milli)/1000.0, 'f', -1, 64)
}

func gibibytes(b uint64) string {
	return strconv.FormatFloat(math.Round(float64(b)/float64(1<<30)*10)/10, 'f', -1, 64) + "GiB"
}

func (l *Ledger) checkFreshID(id string) error {
	if _, ok := l.leaseOf[id]; ok {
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
		used := w.spec.cost(r)
		for _, le := range l.leases {
			if le.admit > w.spec.admit {
				used += le.cost(r)
			}
		}
		// safety: judged against the capacity the host offers now, so steady external load cannot let a
		// stream of younger work hold the head out; a head larger than that waits for the idle floor
		remaining[r] = l.capacityNow(r) - used
	}
	keepLeast(reserved.all, remaining)
	budget := l.scheduling.backfillDelayMS(w.spec.class)
	if slack := budget - w.backfillDelayMS; slack > 0 {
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
		if cost := candidate.cost(r); cost > 0 && cost > room {
			return true
		}
	}
	return false
}

func (s spec) cost(r resource) int64 {
	if r == resourceCores {
		return s.milliCores
	}
	return int64(s.memory)
}

func (le *lease) cost(r resource) int64 {
	if r == resourceCores {
		return le.milliCores
	}
	return int64(le.memory)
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
	return a.milliCores > 0 && b.milliCores > 0 || a.memory > 0 && b.memory > 0
}

func (l *Ledger) starvedByYounger(w spec, r resource) bool {
	var used, usedOlder int64
	for _, le := range l.leases {
		used += le.cost(r)
		if le.admit <= w.admit {
			usedOlder += le.cost(r)
		}
	}
	demand, capacity := w.cost(r), l.capacityNow(r)
	return !fitsCost(used, demand, capacity) && fitsCost(usedOlder, demand, capacity)
}

func (l *Ledger) capacityNow(r resource) int64 {
	if r == resourceCores {
		return min(l.totalMilliCores, l.headroomMilliCores)
	}
	return int64(min(l.totalMemory, l.headroomMemory))
}

func fitsCost(used, cost, capacity int64) bool {
	return used <= capacity && cost <= capacity-used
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

func (l *Ledger) fits(s spec) bool {
	if l.usedMilliCores == 0 && l.usedMemory == 0 {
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

func (l *Ledger) grant(s spec, kind EventKind) (Lease, []Event) {
	normal := s
	normal.burstCores = false
	usedBurst := s.burstCores && !l.fits(normal)
	l.leaseSeq++
	id := LeaseID(fmt.Sprintf("lease-%d", l.leaseSeq))
	token := l.mintToken()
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
	}
	l.tokens[token] = id
	l.leaseOf[s.id] = id
	ev := l.newEvent(kind, s.id)
	ev.Capacity = &GrantCapacity{
		Before: before, After: l.availableHost(),
		BudgetMilliCores: l.totalMilliCores, HeadroomMilliCores: l.headroomMilliCores, ChargeMilliCores: s.milliCores,
	}
	ev.Lease = id
	return Lease{ID: id, Token: token}, []Event{ev}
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
		_, grantEvents := l.grant(w.spec, EventPromoted)
		events = append(events, grantEvents...)
	}
}

func (l *Ledger) nextPromotable() int {
	i, _ := l.scanWaiters(true, spec{})
	return i
}

// safety: only exchange positions held by one run at the same priority and class.
// Each position carries its age. Overdue waiters keep their protected turn.
func (l *Ledger) rankWaiters(arrived *waiter) {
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
		return
	}
	group = append(group, arrived)
	slices.SortFunc(group, func(a, b *waiter) int { return cmp.Compare(a.spec.admit, b.spec.admit) })
	type position struct{ admit, arrival uint64 }
	held := make([]position, len(group))
	for i, w := range group {
		held[i] = position{w.spec.admit, w.arrival}
	}
	slices.SortStableFunc(group, func(a, b *waiter) int { return cmp.Compare(b.spec.rank, a.spec.rank) })
	for i, w := range group {
		if held[i].admit > w.spec.admit {
			w.yielded++
		}
		if w.spec.ownerAdmit == w.spec.admit {
			w.spec.ownerAdmit = held[i].admit
		}
		w.spec.admit, w.arrival = held[i].admit, held[i].arrival
	}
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
	if l.scheduling.AgingEvery != 0 {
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

func (l *Ledger) classScore(s spec) int {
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
