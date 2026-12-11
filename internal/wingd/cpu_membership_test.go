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
			if sample.retainedCores() != tc.want {
				t.Fatalf("continued CPU %.3f, want %.3f", sample.retainedCores(), tc.want)
			}
			sample.assignLive(3, 2, .25)
			if got := sample.unassignedCores(map[int]float64{2: .25}); got != max(0, tc.want-.25) {
				t.Fatalf("overlapping direct and aggregate CPU %.3f", got)
			}
			sample.receipt(.125)
			d.changeMembershipLocked(coverageRevoked)
			if got := sample.retainedCores(); got != .125 {
				t.Fatalf("revoked ownership retained %.3f", got)
			}
		})
	}
}
