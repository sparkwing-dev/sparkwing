package wingd

import (
	"testing"
	"time"
)

func TestCPUMembershipCoversBothEndpointsAndPublication(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	c := &conn{pid: 7, role: roleHolder, startAt: time.Now().Add(-time.Hour)}
	d.byRun = map[string]*conn{"job": c}
	start := time.Now()
	d.changeMembershipLocked()
	roots := d.holderSample()
	sampler := newOwnedCPUSampler()
	census := func(roots []OwnedRoot, at time.Time, child float64) map[int]float64 {
		return sampler.creditScan(map[int]ownedProcess{
			7: {identity: processIdentity{7, 1}, startedAt: c.startAt},
			8: {identity: processIdentity{8, 2}, parentPID: 7, startedAt: c.startAt, cpuSeconds: child},
		}, roots, scanWindow{startedListingAt: at, readAt: at}, 2)
	}
	census(roots, start, 0)
	d.changeMembershipLocked()
	d.changeMembershipLocked()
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
	d.changeMembershipLocked()
	if jobs := d.recordJobCPU(roots, stable, start.Add(2*time.Second)); len(jobs) != 0 {
		t.Fatalf("published stale job observations %v", jobs)
	}
	if owned, _, _, _ := d.ownedBusyLocked(roots, stable); owned != 0 {
		t.Fatalf("published %.3f stale owned cores", owned)
	}
}
