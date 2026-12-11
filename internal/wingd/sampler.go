package wingd

import (
	"runtime"
	"strconv"
	"sync"
	"time"
)

type HostStat struct {
	hostCPUs           float64
	cpuAffinity        string
	scopedCPU          *cpuScopeReading
	sampleFailed       bool
	deferredOwnedCores float64
	cpuWindowUnchanged bool
	TotalCores         float64

	TotalMemoryBytes uint64

	LoadAverage float64

	BusyCores float64
	// KnownExternalCores is the lower bound on CPU proven external during the sampled interval.
	KnownExternalCores           float64
	HasExternalBreakdown         bool
	CPUWindowStart, CPUWindowEnd time.Time

	FreeMemoryBytes uint64

	LoadMeasured bool

	CPUMeasured bool

	MemoryMeasured bool
}

type HostSampler interface {
	Sample() (HostStat, error)
}

type pairedHostOwnedSampler interface {
	SampleWithOwned(roots []OwnedRoot, arbitratedCores float64) (HostStat, map[int]float64, bool, error)
}

type hostSamplerOnly struct {
	HostSampler
}

type platformSampler struct {
	cpu          cpuTracker
	lastHostRead time.Time
}

func (p *platformSampler) Sample() (HostStat, error) {
	stat, err := sampleHost()
	if err != nil {
		p.cpu = cpuTracker{}
		p.lastHostRead = time.Time{}
		return stat, err
	}
	p.cpu.sampleCPU(&stat)
	now := time.Now()
	if stat.CPUMeasured {
		stat.CPUWindowStart, stat.CPUWindowEnd = p.lastHostRead, now
	}
	p.lastHostRead = now
	return stat, nil
}

type ProcSampler interface {
	CPUUsage(pid int) (ProcUsage, bool)
}

type procBatchSampler interface {
	CPUUsages(pids []int) map[int]ProcUsage
}

// OwnedRoot is one run's root process and the moment the daemon began holding
// that run, which bounds how old the run's processes can be.
type OwnedRoot struct {
	PID       int
	HeldSince time.Time
	// Members are processes outside PID's tree whose own trees count toward the job's measured usage.
	uncertainFamilySince time.Time
	registered           map[int]*commandCounters
	Members              []int
	Births               map[int]string
	finished             []commandExit
	retired              bool
	treeOnly             bool
	scope                *jobCPUScope
	custody              *familyCustody
	familyObservedSince  time.Time
	ownership            *ownershipSample
	leaseRootSince       time.Time
}

// OwnedCPUSampler reports the CPU each held run's process tree ran, keyed by
// the root pid the caller asked about. A process under more than one root
// counts once, against its nearest ancestor root.
//
// An implementation leaves a root out of the map where no figure could be
// computed for it, and gives it a zero only where it ran no measurable CPU.
// Both answers grant the same cores, so a zero in place of an absence costs no
// capacity and reports the daemon as measuring cleanly while it is not.
//
// measured reports whether the host's process table was read at all. It is
// false where the read failed, and also where the platform has no way to
// measure owned CPU; either leaves byRoot empty and says nothing about any
// individual root. A platform answering false forever states a capability
// rather than a fault on the box, so a count tracking every reading there is
// the expected shape. An empty map with measured true says the table was read
// and every root in it was individually unreadable, a different fault.
//
// arbitratedCores is the daemon's scheduling capacity. A Linux quota limits
// CPU time per period; observed CPU over a shorter interval can exceed it.
type OwnedCPUSampler interface {
	CPUUsage(roots []OwnedRoot, arbitratedCores float64) (byRoot map[int]float64, measured bool)
}

type ownedProcSampler struct {
	//lint:ignore U1000 used by platform implementations
	mu             sync.Mutex
	last           map[processIdentity]cpuSample
	lastMembership *cpuMembership
	lastFamily     map[int]processCPUReading
	lastAt         time.Time
	seenSince      time.Time
}

func newOwnedCPUSampler() *ownedProcSampler {
	return &ownedProcSampler{last: map[processIdentity]cpuSample{}}
}

func (s *ownedProcSampler) CPUUsage(roots []OwnedRoot, arbitratedCores float64) (map[int]float64, bool) {
	if len(roots) == 0 {
		// safety: the samples and the clock they are read against move together.
		// Keeping either across a stretch with nothing held leaves this window open
		// across intervals nobody was watching a tree, and holding one again then
		// charges it that whole stretch in a single reading.
		s.forgetSamples(time.Now())
		return nil, true
	}
	return s.sampleOwned(roots, arbitratedCores)
}

func newProcSampler() *procSampler {
	return &procSampler{
		last: map[int]cpuSample{},
		tree: map[int]map[int]struct{}{},
	}
}

func (p *procSampler) CPUUsage(pid int) (ProcUsage, bool) { return p.sample(pid) }

func (p *procSampler) CPUUsages(pids []int) map[int]ProcUsage { return p.sampleMany(pids, nil, nil) }

type processIdentity struct {
	pid        int
	startTicks uint64
}

type commandKey struct {
	pid   int
	birth string
}

type commandExit struct {
	familyUncertain     bool
	registered          *commandCounters
	Owner               int
	HeldSince           time.Time
	StartTicks          uint64
	PID                 int
	Birth, Finished     time.Time
	Seconds             float64
	reapedSeconds       float64
	exclusiveFamily     bool
	familyObservedSince time.Time
	parentChain         []processIdentity
}

func (e commandExit) intervalCPU(start time.Time, prior float64, sampled bool) (float64, bool) {
	if e.registered != nil && !e.registered.uncontested(start) {
		return 0, false
	}
	if sampled {
		delta := e.registered.selfDelta(e.Seconds, e.Seconds-prior)
		return delta, delta >= 0
	}
	if e.registered.inside(start) {
		return e.registered.selfDelta(e.Seconds, e.Seconds), true
	}
	if e.Birth.Before(start) || e.Birth.Before(e.HeldSince) {
		return 0, false
	}
	return e.registered.selfDelta(e.Seconds, e.Seconds), true
}

type processCPUReading struct {
	anchor     bool
	enrolledAt time.Time
	// safety: a boot-clock lower bound orders first-sight CPU against enrollment despite a wall-clock change.
	earliestBirth    time.Time
	parentUncertain  bool
	reapedSeconds    float64
	reapsUncertain   bool
	parentStartTicks uint64
	startTicks       uint64
	parentPID        int
	birth            time.Time
	cpuSeconds       float64
	owner            int
	ownerSince       time.Time
}

func (p ownedProcess) birthToken() string {
	if runtime.GOOS == "windows" {
		return strconv.FormatInt(p.startedAt.UnixNano(), 10)
	}
	return strconv.FormatUint(p.identity.startTicks, 10)
}

type ownedProcess struct {
	parentPID  int
	identity   processIdentity
	cpuSeconds float64
	startedAt  time.Time
}

func ownersByNearestRoot(parentOf map[int]int, rootPIDs map[int]struct{}) map[int]int {
	owners := make(map[int]int, len(parentOf))
	unowned := make(map[int]struct{}, len(parentOf))
	var chain []int
	for pid := range parentOf {
		chain = chain[:0]
		root, found := 0, false
		for current := pid; ; {
			if known, ok := owners[current]; ok {
				root, found = known, true
				break
			}
			if _, ok := unowned[current]; ok {
				break
			}
			if _, ok := rootPIDs[current]; ok {
				root, found = current, true
				chain = append(chain, current)
				break
			}
			chain = append(chain, current)
			next, ok := parentOf[current]
			if !ok || next <= 0 || len(chain) > len(parentOf) {
				break
			}
			current = next
		}
		for _, walked := range chain {
			if found {
				owners[walked] = root
			} else {
				unowned[walked] = struct{}{}
			}
		}
	}
	return owners
}

func ownedTreeOwners(parents map[int]int, roots []OwnedRoot) map[int]int {
	scopes := make(map[int]*jobCPUScope, len(roots))
	anchors := make(map[int]struct{}, len(roots))
	destinations := make(map[int]int, len(roots))
	for _, root := range roots {
		if _, present := parents[root.PID]; root.retired || !present {
			continue
		}
		scopes[root.PID] = root.scope
		anchors[root.PID] = struct{}{}
		destinations[root.PID] = root.PID
	}
	for _, root := range roots {
		if _, present := anchors[root.PID]; !present {
			continue
		}
		for _, member := range root.Members {
			if _, present := parents[member]; !present {
				continue
			}
			owner, exists := destinations[member]
			if !exists {
				anchors[member] = struct{}{}
				destinations[member] = root.PID
			} else if owner != member && owner != root.PID {
				destinations[member] = -1
			}
		}
	}
	owners := ownersByNearestRoot(parents, anchors)
	for pid, anchor := range owners {
		if owner := destinations[anchor]; owner != 0 {
			owners[pid] = owner
		} else {
			delete(owners, pid)
		}
	}
	for pid, owner := range owners {
		if pid != owner && pid > 0 && owner > 0 {
			if scope := scopes[owner]; scope != nil {
				scope.descendants = true
			}
		}
	}
	return owners
}

func verifiedRoots(roots []OwnedRoot, valid func(int, string) bool) []OwnedRoot {
	verified := make([]OwnedRoot, 0, len(roots))
	for _, root := range roots {
		if root.retired || !valid(root.PID, root.Births[root.PID]) {
			if root.scope != nil {
				root.scope.partial = true
			}
			continue
		}
		var members []int
		for _, pid := range root.Members {
			if valid(pid, root.Births[pid]) {
				members = append(members, pid)
			} else if root.scope != nil {
				root.scope.partial = true
			}
		}
		root.Members = members
		verified = append(verified, root)
	}
	return verified
}

func ownedProcessOwners(roots []OwnedRoot, processes map[int]ownedProcess) map[processIdentity]int {
	parentOf := make(map[int]int, len(processes))
	for processID, process := range processes {
		parentOf[processID] = process.parentPID
	}
	byPID := ownedTreeOwners(parentOf, roots)
	owners := make(map[processIdentity]int, len(byPID))
	for processID, root := range byPID {
		if root > 0 {
			owners[processes[processID].identity] = root
		}
	}
	return owners
}

func (s *ownedProcSampler) forgetSamples(now time.Time) {
	// safety: the samples and the clock they are read against move together, so
	// no later window can span a stretch this sampler sat out.
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastMembership = nil
	s.last, s.lastFamily, s.lastAt, s.seenSince = nil, nil, now, now
}

// safety: a failed census supplies no starting point for a live delta or an exit receipt.
func (s *ownedProcSampler) unreadableCensus() (map[int]float64, float64, bool) {
	s.forgetSamples(time.Time{})
	return nil, 0, false
}

// safety: one argument, because two adjacent times of the same type invite a
// transposition that dates against the scan's end.
type scanWindow struct {
	startedListingAt time.Time
	readAt           time.Time
}

func (s *ownedProcSampler) creditScan(
	processes map[int]ownedProcess,
	roots []OwnedRoot,
	window scanWindow,
	physicalCores float64,
) map[int]float64 {
	byRoot, _ := s.creditFamilyScan(processes, nil, roots, window, physicalCores)
	return byRoot
}

func (s *ownedProcSampler) creditFamilyScan(processes map[int]ownedProcess, family map[int]processCPUReading, roots []OwnedRoot, window scanWindow, physicalCores float64) (map[int]float64, float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lastAt.IsZero() && !window.readAt.After(s.lastAt) {
		return nil, 0
	}
	sample := ownershipOf(roots)
	sample.begin(&s.lastMembership)
	var exits []commandExit
	for _, root := range roots {
		exits = append(exits, root.finished...)
	}
	completed := make(map[processLease]float64)
	var deferred float64
	if len(s.lastFamily) > 0 && len(family) > 0 {
		completed, deferred = reapedCPUInterval(s.lastFamily, family, exits, s.lastAt, window.readAt, physicalCores, roots)
	}
	for _, exit := range exits {
		if s.lastAt.IsZero() || !exit.Finished.After(s.lastAt) || exit.Finished.After(window.readAt) {
			continue
		}
		id := processIdentity{pid: exit.PID, startTicks: exit.StartTicks}
		if live, seen := processes[exit.PID]; seen && live.identity == id {
			delete(processes, exit.PID)
		}
		prior, seen := s.last[id]
		if seen && (prior.owner != exit.Owner || prior.at.Before(exit.HeldSince)) && !exit.registered.inside(s.lastAt) {
			continue
		}
		used, ok := exit.intervalCPU(s.lastAt, prior.cpuSeconds, seen)
		if ok {
			cores := used / window.readAt.Sub(s.lastAt).Seconds()
			sample.receipt(cores)
			completed[processLease{exit.Owner, exit.HeldSince.UTC()}] += cores
		}
	}
	verified := verifiedRoots(roots, func(pid int, token string) bool {
		proc, present := processes[pid]
		return present && (token == "" || token == proc.birthToken())
	})
	owners := ownedProcessOwners(verified, processes)
	if sample != nil && family == nil {
		family = liveCPUReadings(processes, owners, verified)
	}
	sample.measureContinuing(s.lastFamily, family, exits, s.lastAt, window.readAt, physicalCores)
	byRoot, next := ownedCPUByRoot(s.last, processes, owners, verified, s.lastAt, s.seenSince, window.readAt, physicalCores)
	deferred += sample.unassignedCores(byRoot)
	for _, root := range roots {
		key := processLease{root.PID, root.HeldSince.UTC()}
		if cores, present := completed[key]; present {
			byRoot[root.PID] += cores
			delete(completed, key)
		}
	}
	for _, cores := range completed {
		deferred += cores
	}
	s.last, s.lastFamily, s.lastAt, s.seenSince = next, family, window.readAt, window.startedListingAt
	return byRoot, deferred
}

func ownedCPUByRoot(
	previous map[processIdentity]cpuSample,
	processes map[int]ownedProcess,
	owners map[processIdentity]int,
	roots []OwnedRoot,
	lastAt time.Time,
	seenSince time.Time,
	now time.Time,
	physicalCores float64,
) (map[int]float64, map[processIdentity]cpuSample) {
	// safety: with no reading behind it there is no window, and a process's
	// counter says nothing about when its CPU ran. Leaving the window at zero
	// is what sends such a root out of the map rather than crediting it a
	// figure measured against the daemon's own start.
	window := 0.0
	if !lastAt.IsZero() {
		window = now.Sub(lastAt).Seconds()
	}
	rootByPID := make(map[int]OwnedRoot, len(roots))
	for _, root := range roots {
		rootByPID[root.PID] = root
	}
	creditable := creditableRoots(previous, processes, roots, lastAt, now)
	next := make(map[processIdentity]cpuSample, len(owners))
	byRoot := make(map[int]float64, len(owners))
	firstSight := make(map[int]float64, len(owners))
	unreadable := map[int]struct{}{}
	for identity, root := range owners {
		process, ok := processes[identity.pid]
		if !ok {
			continue
		}
		next[identity] = cpuSample{cpuSeconds: process.cpuSeconds, at: now, owner: root}
		if _, ok := creditable[root]; !ok || !rootByPID[root].coversCPU(identity.pid, process.startedAt, lastAt) {
			continue
		}
		prior, seen := previous[identity]
		if !seen {
			if !startedInWindow(process.startedAt, seenSince, now) && !rootByPID[root].registered[identity.pid].inside(lastAt) {
				// safety: a counter covering time nobody watched charges this window for
				// CPU that ran outside it.
				unreadable[root] = struct{}{}
				continue
			}
			used := rootByPID[root].registered[identity.pid].selfDelta(process.cpuSeconds, process.cpuSeconds)
			firstSight[root] += used
			if window > 0 {
				rootByPID[root].ownership.assignLive(identity.pid, root, used/window)
			}
			continue
		}
		wall := now.Sub(prior.at).Seconds()
		delta := rootByPID[root].registered[identity.pid].selfDelta(process.cpuSeconds, process.cpuSeconds-prior.cpuSeconds)
		if delta != 0 && ((prior.owner != 0 && prior.owner != root) || rootByPID[root].HeldSince.After(prior.at)) && !rootByPID[root].registered[identity.pid].inside(lastAt) {
			unreadable[root] = struct{}{}
			continue
		}
		if wall <= 0 || delta < 0 {
			// safety: a counter that stood still or ran backwards says nothing about
			// this process, and the rest of the tree's figure without it is short by an
			// unknown amount. A short figure still subtracts from external, so the tree
			// goes unmeasured rather than admitting against CPU nobody could read.
			unreadable[root] = struct{}{}
			continue
		}
		rate := delta / wall
		byRoot[root] += rate
		rootByPID[root].ownership.assignLive(identity.pid, root, rate)
	}
	for root, cpuSeconds := range firstSight {
		credit, ok := firstSightCredit(cpuSeconds, window, physicalCores)
		if !ok {
			delete(byRoot, root)
			continue
		}
		byRoot[root] += credit
	}
	for root := range unreadable {
		delete(byRoot, root)
	}
	measureUnownedSurvivors(previous, processes, next, now)
	return byRoot, next
}

func measureUnownedSurvivors(
	previous map[processIdentity]cpuSample,
	processes map[int]ownedProcess,
	next map[processIdentity]cpuSample,
	now time.Time,
) {
	// safety: a process the daemon stopped owning is still measured while it
	// runs, so re-holding its tree charges only the CPU this reading covers.
	for identity := range previous {
		if _, taken := next[identity]; taken {
			continue
		}
		process, alive := processes[identity.pid]
		if !alive || process.identity != identity {
			continue
		}
		next[identity] = cpuSample{cpuSeconds: process.cpuSeconds, at: now, owner: -1}
	}
}

func creditableRoots(
	previous map[processIdentity]cpuSample,
	processes map[int]ownedProcess,
	roots []OwnedRoot,
	lastAt time.Time,
	now time.Time,
) map[int]struct{} {
	creditable := make(map[int]struct{}, len(roots))
	for _, root := range roots {
		process, ok := processes[root.PID]
		if !ok {
			continue
		}
		if _, based := previous[process.identity]; based {
			creditable[root.PID] = struct{}{}
			continue
		}
		// safety: with no reading for the root itself the daemon was not watching this
		// tree, so only a run that began holding since the last reading can have run
		// all its CPU inside the window. An older one stays unmeasured.
		if !root.HeldSince.IsZero() && !root.HeldSince.Before(lastAt) && !root.HeldSince.After(now) {
			creditable[root.PID] = struct{}{}
		}
	}
	return creditable
}

const processDatingSlack = 10 * time.Millisecond

func startedInWindow(startedAt, seenSince, now time.Time) bool {
	// safety: the slack is a clock tick, because a start time and an uptime each floor
	// to one and a process dated a tick early is not evidence it predates the scan.
	if seenSince.IsZero() {
		return false
	}
	return !startedAt.Before(seenSince.Add(-processDatingSlack)) && !startedAt.After(now)
}

func firstSightCredit(cpuSeconds, window, physicalCores float64) (float64, bool) {
	// safety: processes first seen in one tree ran all their CPU inside this window,
	// so the whole total belongs here. More than the window could hold proves some of
	// it predates the window, and nothing here can say how much, so the tree's figure
	// cannot stand. The ceiling bounds instantaneous parallelism.
	if window <= 0 || physicalCores <= 0 || cpuSeconds > window*physicalCores {
		return 0, false
	}
	return cpuSeconds / window, true
}

type ProcUsage struct {
	Fraction      float64
	HasDescendant bool
}

type procSampler struct {
	//lint:ignore U1000 used by platform implementations
	mu          sync.Mutex
	last        map[int]cpuSample
	tree        map[int]map[int]struct{}
	metrics     map[int]*processMetrics
	measurement *procSampler
	families    ownedProcSampler
}

type cpuSample struct {
	owner      int
	cpuSeconds float64
	at         time.Time
	startTicks uint64
}

func processCPUFraction(previous, current cpuSample) (float64, bool) {
	if previous.startTicks == 0 || previous.startTicks != current.startTicks {
		return 0, false
	}
	wall := current.at.Sub(previous.at).Seconds()
	delta := current.cpuSeconds - previous.cpuSeconds
	if wall <= 0 || delta < 0 {
		return 0, false
	}
	return delta / wall, true
}

func collectSubtree(root int, children map[int][]int, extra ...int) []int {
	var out []int
	seen := map[int]bool{}
	stack := append([]int{root}, extra...)
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
		stack = append(stack, children[n]...)
	}
	return out
}
