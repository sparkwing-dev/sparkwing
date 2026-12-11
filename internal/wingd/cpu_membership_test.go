package wingd

import (
	"maps"
	"net/http"
	"testing"
	"time"
)

func TestCPUMembershipCoversBothEndpointsAndPublication(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	c := &conn{pid: 7, role: roleHolder, startAt: time.Now().Add(-time.Hour)}
	d.byRun = map[string]*conn{"job": c}
	start := time.Now()
	d.changeMembershipLocked(coverageRevoked)
	roots := d.holderSample()
	sampler := newOwnedCPUSampler()
	census := func(roots []OwnedRoot, at time.Time, child float64) map[int]float64 {
		return sampler.creditScan(map[int]ownedProcess{
			7: {identity: processIdentity{7, 1}, startedAt: c.startAt},
			8: {identity: processIdentity{8, 2}, parentPID: 7, startedAt: c.startAt, cpuSeconds: child},
		}, roots, scanWindow{startedListingAt: at, readAt: at}, 2)
	}
	census(roots, start, 0)
	d.changeMembershipLocked(coverageRevoked)
	d.changeMembershipLocked(coverageRevoked)
	roots = d.holderSample()
	roots[0].scope.partial = false
	mixed := census(roots, start.Add(time.Second), .5)
	if mixed[7] != 0 || !roots[0].scope.partial {
		t.Fatalf("mixed membership credited %v", mixed)
	}
	roots = d.holderSample()
	roots[0].scope.partial = false
	stable := census(roots, start.Add(2*time.Second), 1)
	if stable[7] != .5 {
		t.Fatalf("stable ownership credited %v", stable)
	}
	if jobs := d.recordJobCPU(roots, stable, start.Add(2*time.Second)); jobs[7] != .5 {
		t.Fatalf("stable job observation %v", jobs)
	}
	d.changeMembershipLocked(coverageRevoked)
	if jobs := d.recordJobCPU(roots, stable, start.Add(2*time.Second)); len(jobs) != 0 {
		t.Fatalf("published stale job observations %v", jobs)
	}
	if owned, _, _, _ := d.ownedBusyLocked(roots, stable); owned != 0 {
		t.Fatalf("published %.3f stale owned cores", owned)
	}
}

func TestCPUMembershipPreservesAdmissionAcrossAdditions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		change     membershipChange
		stage      string
		wantActive bool
	}{
		{"unchanged", coveragePreserved, "none", true},
		{"add between readings", coveragePreserved, "between", true},
		{"add after root capture", coveragePreserved, "captured", true},
		{"add before publication", coveragePreserved, "publication", true},
		{"remove between readings", coverageRevoked, "between", false},
		{"remove after root capture", coverageRevoked, "captured", false},
		{"remove before publication", coverageRevoked, "publication", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			input := admissionTestInput(t, "builder", .25)
			if state := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input)); state.State != "granted" {
				t.Fatal(state)
			}
			root := input.RootPID
			worker := root + 1
			at := time.Now()
			born := at.Add(-time.Hour)
			sampler := newOwnedCPUSampler()
			capture := func() []OwnedRoot {
				roots := d.holderSample()
				roots[0].Births[root] = (ownedProcess{identity: processIdentity{root, 1}, startedAt: born}).birthToken()
				return roots
			}
			census := func(roots []OwnedRoot, end time.Time, used float64) (map[int]float64, float64) {
				return sampler.creditFamilyScan(map[int]ownedProcess{
					root:   {identity: processIdentity{root, 1}, startedAt: born},
					worker: {identity: processIdentity{worker, 2}, parentPID: root, startedAt: born, cpuSeconds: used},
				}, nil, roots, scanWindow{startedListingAt: end, readAt: end}, 2)
			}
			census(capture(), at, 0)
			change := func(stage string) {
				if tc.stage == stage {
					done := make(chan struct{})
					go func() { d.mu.Lock(); d.changeMembershipLocked(tc.change); d.mu.Unlock(); close(done) }()
					<-done
				}
			}
			change("between")
			roots := capture()
			change("captured")
			owned, shared := census(roots, at.Add(time.Second), 1)
			change("publication")
			jobs := d.recordJobCPU(roots, owned, at.Add(time.Second))
			if tc.stage != "none" && len(jobs) > 0 {
				t.Fatalf("ambiguous per-job CPU %v", jobs)
			}
			d.applyHeadroomForRoots(HostStat{TotalCores: 2, BusyCores: 2, CPUMeasured: true, TotalMemoryBytes: 8 << 30, deferredOwnedCores: shared}, roots, owned, true)
			want := 2.
			if tc.wantActive {
				want = 1
			}
			if d.externalCores != want {
				t.Fatalf("external cores %.3f, want %.3f; owned %v, shared %.3f", d.externalCores, want, owned, shared)
			}
			state := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "waiter", .5)))
			if (state.State == "granted") != tc.wantActive {
				t.Fatalf("waiter %s, expected grant %v", state.State, tc.wantActive)
			}
		})
	}
}

func TestCPUMembershipRequiresAnUnbrokenPathToTheOriginalAnchor(t *testing.T) {
	start := time.Now()
	row := func(id uint64, parent int, parentBirth uint64, owner int, anchor bool) processCPUReading {
		return processCPUReading{startTicks: id, parentPID: parent, parentStartTicks: parentBirth, owner: owner, anchor: anchor}
	}
	old := map[int]processCPUReading{1: row(10, 0, 0, 1, true), 2: row(20, 1, 10, 1, false), 3: row(30, 2, 20, 1, false), 4: row(40, 0, 0, 4, true)}
	for _, tc := range []struct {
		name    string
		change  func(map[int]processCPUReading)
		receipt bool
		want    float64
	}{
		{"same chain", func(map[int]processCPUReading) {}, false, .75},
		{"nested claim", func(m map[int]processCPUReading) { m[2] = row(20, 1, 10, 2, true); m[3] = row(30, 2, 20, 2, false) }, false, .75},
		{"reparented ancestor", func(m map[int]processCPUReading) { m[2] = row(20, 4, 40, 4, false); m[3] = row(30, 2, 20, 4, false) }, false, 0},
		{"recycled ancestor", func(m map[int]processCPUReading) { m[2] = row(21, 1, 10, 1, false); m[3] = row(30, 2, 21, 1, false) }, false, 0},
		{"ambiguous parent edge", func(m map[int]processCPUReading) { p := m[2]; p.parentUncertain = true; m[2] = p }, false, 0},
		{"recycled worker", func(m map[int]processCPUReading) { m[3] = row(31, 2, 20, 1, false) }, false, 0},
		{"missing parent", func(m map[int]processCPUReading) { delete(m, 2) }, false, 0},
		{"missing old anchor", func(m map[int]processCPUReading) { m[1] = row(10, 4, 40, 4, false) }, false, 0},
		{"receipt for live zombie", func(map[int]processCPUReading) {}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Daemon{}
			d.changeMembershipLocked(coveragePreserved)
			previous := d.membership
			d.changeMembershipLocked(coveragePreserved)
			sample := &ownershipSample{membership: d.membership}
			sample.begin(&previous)
			after := maps.Clone(old)
			tc.change(after)
			child := after[3]
			child.cpuSeconds = .75
			after[3] = child
			var exits []commandExit
			if tc.receipt {
				exits = []commandExit{{PID: 3, StartTicks: 30, Finished: start.Add(time.Second)}}
			}
			sample.measureContinuing(old, after, exits, start, start.Add(time.Second), 2)
			if sample.unassignedCores(nil) != tc.want {
				t.Fatalf("continued CPU %.3f, want %.3f", sample.unassignedCores(nil), tc.want)
			}
			sample.assignLive(3, 2, .25)
			if got := sample.unassignedCores(map[int]float64{2: .25}); got != max(0, tc.want-.25) {
				t.Fatalf("overlapping direct and aggregate CPU %.3f", got)
			}
			sample.receipt(.125)
			d.changeMembershipLocked(coverageRevoked)
			if got, _, _, _ := d.ownedBusyLocked([]OwnedRoot{{ownership: sample}}, nil); got != .125 {
				t.Fatalf("revoked ownership retained %.3f", got)
			}
		})
	}
}

func TestFirstWindowCPURequiresDatedAncestry(t *testing.T) {
	start := time.Now()
	end := start.Add(time.Second)
	enrolled := start.Add(100 * time.Millisecond)
	born := start.Add(300 * time.Millisecond)
	for _, tc := range []struct {
		name     string
		edit     func(map[int]processCPUReading)
		terminal bool
		want     float64
	}{
		{"after enrollment", func(map[int]processCPUReading) {}, false, .25},
		{"before enrollment", func(r map[int]processCPUReading) {
			p := r[3]
			p.earliestBirth = enrolled.Add(-time.Nanosecond)
			r[3] = p
		}, false, 0},
		{"same clock tick", func(r map[int]processCPUReading) { p := r[3]; p.earliestBirth = enrolled; r[3] = p }, false, 0},
		{"before window", func(r map[int]processCPUReading) { p := r[3]; p.earliestBirth = start.Add(-time.Second); r[3] = p }, false, 0},
		{"missing kernel birth", func(r map[int]processCPUReading) { p := r[3]; p.earliestBirth = time.Time{}; r[3] = p }, false, 0},
		{"ambiguous parent edge", func(r map[int]processCPUReading) { p := r[3]; p.parentUncertain = true; r[3] = p }, false, 0},
		{"missing enrollment", func(r map[int]processCPUReading) { p := r[2]; p.enrolledAt = time.Time{}; r[2] = p }, false, 0},
		{"parent identity changed", func(r map[int]processCPUReading) { p := r[2]; p.startTicks++; r[2] = p }, false, 0},
		{"impossible since birth", func(r map[int]processCPUReading) { p := r[3]; p.cpuSeconds = 1.5; r[3] = p }, false, 0},
		{"verified exit", func(map[int]processCPUReading) {}, true, 0},
		{"nested new ancestor", func(r map[int]processCPUReading) {
			r[4] = processCPUReading{owner: 2, parentPID: 2, startTicks: 40, parentStartTicks: 20, earliestBirth: enrolled.Add(time.Millisecond)}
			p := r[3]
			p.parentPID, p.parentStartTicks = 4, 40
			r[3] = p
		}, false, .25},
		{"adopted by init", func(r map[int]processCPUReading) { r[1] = r[2]; delete(r, 2); p := r[3]; p.parentPID = 1; r[3] = p }, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coverage := &familyCustody{since: start}
			sample := &ownershipSample{membership: &cpuMembership{coverage: coverage}}
			rows := map[int]processCPUReading{
				2: {anchor: true, startTicks: 20, owner: 2, enrolledAt: enrolled},
				3: {parentPID: 2, parentStartTicks: 20, startTicks: 30, owner: 2, earliestBirth: born, cpuSeconds: .25},
			}
			tc.edit(rows)
			var exits []commandExit
			if tc.terminal {
				exits = []commandExit{{PID: 3, StartTicks: 30, Finished: end}}
			}
			sample.measureContinuing(nil, rows, exits, start, end, 2)
			if got := sample.unassignedCores(nil); got != tc.want {
				t.Fatalf("retained %.3f, want %.3f", got, tc.want)
			}
			sample.assignLive(3, 2, .125)
			if got := sample.unassignedCores(map[int]float64{2: .125}); got != max(0, tc.want-.125) {
				t.Fatalf("additional machine-only CPU %.3f", got)
			}
			sample.receipt(.1)
			coverage.closed.Store(true)
			if got, _, _, _ := (&Daemon{}).ownedBusyLocked([]OwnedRoot{{ownership: sample}}, nil); got != .1 {
				t.Fatalf("publication after loss retained %.3f", got)
			}
		})
	}
}

func TestFirstWindowCPURequiresContinuousOuterCoverageAcrossNestedClaims(t *testing.T) {
	const used = .2
	check := func(t *testing.T, scope string, expected float64, depth, claims int, differentJob, reverse bool) {
		t.Helper()
		start := time.Now()
		end := start.Add(time.Second)
		worker := 3 + depth
		before := make(map[int]processCPUReading)
		rows := make(map[int]processCPUReading)
		coverage := &familyCustody{since: start}
		earlier, later := &cpuMembership{coverage: coverage}, &cpuMembership{coverage: coverage}
		outer := processCPUReading{owner: 2, startTicks: 2, anchor: true, enrolledAt: start.Add(10 * time.Millisecond)}
		if scope == "born before outer enrollment" {
			outer.enrolledAt = start.Add(time.Duration(worker*20-10) * time.Millisecond)
		}
		if scope == "late outer" {
			outer.enrolledAt = start.Add(850 * time.Millisecond)
		}
		rows[2] = outer
		if scope == "present before outer enrollment" {
			before[2] = processCPUReading{startTicks: 2}
		}
		if scope == "revoked" {
			later.coverage = &familyCustody{since: start.Add(800 * time.Millisecond)}
		}
		for pid := 3; pid <= worker; pid++ {
			birth := start.Add(time.Duration(pid*20) * time.Millisecond)
			row := processCPUReading{owner: rows[pid-1].owner, startTicks: uint64(pid), parentPID: pid - 1, parentStartTicks: uint64(pid - 1), earliestBirth: birth}
			if pid == worker {
				row.cpuSeconds = used
			} else {
				if scope == "born before outer enrollment" || scope == "present before outer enrollment" {
					row.cpuSeconds = .025
				}
				if scope == "present before outer enrollment" {
					row.earliestBirth = start.Add(-time.Second)
					old := row
					old.owner, old.cpuSeconds = 0, .01
					before[pid] = old
				}
				if claims&(1<<(pid-3)) != 0 {
					rank := pid
					if reverse {
						rank = worker - pid
					}
					row.anchor = true
					row.enrolledAt = start.Add(time.Duration(700+rank) * time.Millisecond)
					if differentJob {
						row.owner = pid
					}
				}
			}
			if pid == 3 && scope == "uncertain edge" {
				row.parentUncertain = true
			}
			rows[pid] = row
		}
		var exits []commandExit
		if scope == "terminal ancestor" {
			exits = []commandExit{{PID: 3, StartTicks: 3, Finished: end}}
		}
		sample := &ownershipSample{membership: later, previous: earlier}
		sample.measureContinuing(before, rows, exits, start, end, 4)
		got := sample.unassignedCores(nil)
		sample.assignLive(worker, rows[worker].owner, expected/2)
		combined := expected/2 + sample.unassignedCores(map[int]float64{rows[worker].owner: expected / 2})
		if got != expected || combined != expected {
			t.Fatalf("%s, depth=%d claims=%b different job=%v reverse=%v: aggregate %.3f, combined %.3f, want %.3f", scope, depth, claims, differentJob, reverse, got, combined, expected)
		}
	}
	for _, tc := range []struct {
		name string
		want float64
	}{
		{"born under outer", used},
		{"born before outer enrollment", used},
		{"present before outer enrollment", used},
		{"late outer", 0},
		{"revoked", 0},
		{"uncertain edge", 0},
		{"terminal ancestor", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for depth := 1; depth <= 4; depth++ {
				for claims := 0; claims < 1<<depth; claims++ {
					for _, differentJob := range []bool{false, true} {
						for _, reverse := range []bool{false, true} {
							check(t, tc.name, tc.want, depth, claims, differentJob, reverse)
						}
					}
				}
			}
		})
	}
}

func TestFirstWindowCPURequiresEarliestVerifiedEnrollment(t *testing.T) {
	old := time.Now()
	recent := old.Add(time.Second)
	outer := OwnedRoot{PID: 2, leaseRootSince: recent, registered: map[int]*commandCounters{2: {At: old}}}
	inner := OwnedRoot{PID: 3, registered: map[int]*commandCounters{2: {At: recent}}}
	for _, roots := range [][]OwnedRoot{{outer, inner}, {inner, outer}} {
		var row processCPUReading
		for _, root := range roots {
			row.markAnchor(root, 2)
		}
		if !row.anchor || !row.enrolledAt.Equal(old) {
			t.Fatalf("overlapping verified enrollments produced %v, want %v", row.enrolledAt, old)
		}
	}
}

func TestCPUMembershipPublishesReconciledCPUAcrossAdditions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change membershipChange
		before bool
		grant  bool
		want   float64
	}{
		{"unchanged", coveragePreserved, false, false, .75},
		{"addition before accounting", coveragePreserved, true, false, .75},
		{"addition before publication", coveragePreserved, false, false, .75},
		{"holder grant before accounting", coveragePreserved, true, true, .75},
		{"holder grant before publication", coveragePreserved, false, true, .75},
		{"revocation before accounting", coverageRevoked, true, false, .125},
		{"revocation before publication", coverageRevoked, false, false, .125},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now().Add(-2 * time.Second)
			end := start.Add(time.Second)
			held := start.Add(-time.Hour)
			born := start.Add(-time.Minute)
			counters := &commandCounters{At: start.Add(250 * time.Millisecond), Self: .25, Children: .125}
			scope := &familyCustody{since: held}
			previous := &cpuMembership{familyCustody: familyCustody{since: held}, coverage: scope}
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.membership = &cpuMembership{familyCustody: familyCustody{since: counters.At}, coverage: scope}
			sample := &ownershipSample{membership: d.membership}
			const root, command, child = 10, 20, 30
			processes := map[int]ownedProcess{
				root:    {identity: processIdentity{root, 1}, startedAt: born},
				command: {identity: processIdentity{command, 2}, startedAt: born, cpuSeconds: .625},
			}
			roots := []OwnedRoot{{
				PID: root, HeldSince: held, Members: []int{command}, familyObservedSince: held, ownership: sample,
				Births:     map[int]string{root: processes[root].birthToken(), command: processes[command].birthToken()},
				registered: map[int]*commandCounters{command: counters},
				finished: []commandExit{{
					PID: child, StartTicks: 3, Owner: root, HeldSince: held, Finished: end, Seconds: .125,
					registered: &commandCounters{At: counters.At}, parentChain: []processIdentity{{command, 2}},
				}},
			}}
			prior := map[int]processCPUReading{
				root:    {startTicks: 1, owner: root, ownerSince: held, birth: born, anchor: true},
				command: {startTicks: 2, birth: born, cpuSeconds: .1, reapedSeconds: .0625},
			}
			current := maps.Clone(prior)
			current[command] = processCPUReading{
				startTicks: 2, owner: root, ownerSince: held, birth: born, anchor: true,
				enrolledAt: counters.At, cpuSeconds: .625, reapedSeconds: .5,
			}
			sampler := &ownedProcSampler{
				last:       map[processIdentity]cpuSample{{root, 1}: {owner: root, at: start}},
				lastFamily: prior, lastMembership: previous, lastAt: start, seenSince: start,
			}
			change := func() { d.changeMembershipLocked(tc.change) }
			if tc.grant {
				d.familyCustody = &familyCustody{since: held}
				roots[0].custody = d.familyCustody
				roots[0].Members, roots[0].registered = nil, nil
				proc := processes[command]
				proc.parentPID = root
				processes[command] = proc
				row := current[command]
				row.anchor, row.enrolledAt = false, time.Time{}
				row.parentPID, row.parentStartTicks = root, 1
				current[command] = row
				row.cpuSeconds, row.reapedSeconds = counters.Self, counters.Children
				prior[command] = row
				sampler.last[proc.identity] = cpuSample{owner: root, at: start, cpuSeconds: row.cpuSeconds}
				change = func() { d.resetFamilyCustodyLocked(coveragePreserved) }
			}
			if tc.before {
				change()
			}
			owned, shared := sampler.creditFamilyScan(processes, current, roots, scanWindow{startedListingAt: end, readAt: end}, 2)
			if tc.name != "unchanged" && !tc.before {
				change()
			}
			d.applyHeadroomForRoots(HostStat{CPUMeasured: true, TotalCores: 2, BusyCores: 1, TotalMemoryBytes: 8 << 30, deferredOwnedCores: shared}, roots, owned, true)
			if got := 1 - d.externalCores; got != tc.want {
				t.Fatalf("machine credited %.3f, want %.3f (captured roots %v, aggregate only %.3f)", got, tc.want, owned, shared)
			}
		})
	}
}

func TestCPUMembershipKeepsVerifiedCPUWhenASiblingLacksABaseline(t *testing.T) {
	at := time.Now()
	birth := at.Add(-time.Hour)
	root := ownedProcess{identity: processIdentity{10, 1}, startedAt: birth}
	processes := map[int]ownedProcess{10: root, 20: {identity: processIdentity{20, 2}, parentPID: 10, startedAt: birth}}
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	d.changeMembershipLocked(coveragePreserved)
	sampler := newOwnedCPUSampler()
	census := func(end time.Time) ([]OwnedRoot, map[int]float64, float64) {
		roots := []OwnedRoot{{PID: 10, HeldSince: birth, Births: map[int]string{10: root.birthToken()}, ownership: &ownershipSample{membership: d.membership}}}
		owned, shared := sampler.creditFamilyScan(processes, nil, roots, scanWindow{startedListingAt: end, readAt: end}, 2)
		return roots, owned, shared
	}
	census(at)
	worker := processes[20]
	worker.cpuSeconds = .25
	processes[20] = worker
	processes[30] = ownedProcess{identity: processIdentity{30, 3}, parentPID: 10, startedAt: birth, cpuSeconds: 9}
	roots, owned, shared := census(at.Add(time.Second))
	if _, measured := owned[10]; measured || shared != .25 {
		t.Fatalf("incomplete job %v, independently measured machine CPU %.3f", owned, shared)
	}
	d.changeMembershipLocked(coveragePreserved)
	d.applyHeadroomForRoots(HostStat{TotalCores: 2, BusyCores: 1, CPUMeasured: true, TotalMemoryBytes: 8 << 30, deferredOwnedCores: shared}, roots, owned, true)
	if d.externalCores != .75 {
		t.Fatalf("external CPU %.3f, want .750", d.externalCores)
	}
}
