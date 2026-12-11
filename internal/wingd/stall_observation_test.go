package wingd

import (
	"net/http"
	"os"
	"testing"
	"time"
)

func TestStallEvidenceRequiresTheSameCompleteJob(t *testing.T) {
	for _, reason := range []string{"missing", "partial", "new registration", "different lease", "released", "shared measurement", "long gap", "busy"} {
		t.Run(reason, func(t *testing.T) {
			d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
			d.cfg.StallInterval, d.cfg.SampleInterval = time.Second, time.Second
			held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "holder", 2)))
			wait := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "waiter", 2)))
			if wait.State != "queued" {
				t.Fatal(wait.State)
			}
			roots := d.holderSample()
			c := d.admissionTickets[held.ID].participant
			when := time.Now()
			gap := time.Second
			values := map[int]float64{c.pid: 0}
			c.stalled, c.lowSince, c.lastCPU = true, when.Add(-time.Hour), when.Add(-gap)
			switch reason {
			case "missing":
				delete(values, c.pid)
			case "partial":
				roots[0].scope.partial = true
			case "new registration":
				c.changedMeasurement()
			case "different lease":
				roots[0].HeldSince = when.Add(-time.Hour)
			case "released":
				c.role = roleNone
			case "shared measurement":
				d.byRun["other"] = &conn{pid: c.pid, role: roleHolder}
			case "long gap":
				c.lastCPU = when.Add(-time.Hour)
			case "busy":
				values[c.pid] = 1
			}
			jobs := d.recordJobCPU(roots, values, when)
			_, measured := jobs[c.pid]
			if c.stalled || measured != (reason == "long gap" || reason == "busy") {
				t.Fatalf("stalled %v, measured %v", c.stalled, measured)
			}
			if reason == "long gap" && c.lowSince != when {
				t.Fatalf("idle streak spans gap: %v", c.lowSince)
			}
		})
	}
}

func TestStallRecommendationExpiresWithItsObservation(t *testing.T) {
	d := &Daemon{cfg: Config{SampleInterval: time.Second, StallInterval: time.Second}}
	now := time.Now()
	birth, err := admissionProcessBirth(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	c := &conn{stalled: true, lastCPU: now, stallPID: os.Getpid(), stallBirth: birth}
	if !d.reportsStall(c, now) || d.reportsStall(c, now.Add(-time.Second)) || d.reportsStall(c, now.Add(3*time.Second)) {
		t.Fatal("stale or future observation supported a recovery action")
	}
	c.stallBirth = "reused"
	if d.reportsStall(c, now) {
		t.Fatal("reused PID retained a cancellation recommendation")
	}
}

func TestExclusiveFamilyCustodyEndsOnGrantReleaseAndRestore(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	now := time.Now()
	d.cfg.Now = func() time.Time { return now }
	first := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "first", 1)))
	initial := d.holderSample()[0].custody
	if initial == nil || !initial.covers(now) {
		t.Fatal("sole lease has no custody")
	}
	now = now.Add(time.Second)
	second := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "second", 1)))
	if initial.covers(now) || d.familyCustody != nil {
		t.Fatal("overlap retained exclusive custody")
	}
	now = now.Add(time.Second)
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+second.ID, nil))
	remaining := d.holderSample()[0].custody
	if remaining == nil || remaining.covers(now.Add(-time.Second)) || !remaining.covers(now) {
		t.Fatal("remaining holder kept an ambiguous interval")
	}
	now = now.Add(time.Second)
	if err := d.restoreAdmissionPayloadLocked(d.admissionCommitted); err != nil {
		t.Fatal(err)
	}
	restored := d.holderSample()[0]
	if remaining.covers(now) || restored.custody == nil || restored.custody.covers(now.Add(-time.Second)) || !restored.custody.covers(now) || !restored.familyObservedSince.Equal(now) {
		t.Fatal("restore claimed custody before observation resumed")
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodDelete, "/requests/"+first.ID, nil))
	if restored.custody.covers(now) || d.familyCustody != nil {
		t.Fatal("last release left custody active")
	}
}

type repeatedJobCPUSampler struct {
	admissionTestSampler
	end      time.Time
	repeated bool
}

func (s *repeatedJobCPUSampler) SampleWithOwned(roots []OwnedRoot, _ float64) (HostStat, map[int]float64, bool, error) {
	stat, err := s.Sample()
	stat.CPUWindowEnd, stat.cpuWindowUnchanged, stat.CPUMeasured = s.end, s.repeated, !s.repeated
	owned := make(map[int]float64, len(roots))
	for _, root := range roots {
		owned[root.PID] = 0
	}
	return stat, owned, !s.repeated, err
}

func TestRepeatedHostEndpointPreservesOnlyFreshJobEvidence(t *testing.T) {
	d := newHTTPAdmissionTest(t, &admissionMemoryStore{})
	now := time.Now()
	d.cfg.Now = func() time.Time { return now }
	d.cfg.StallInterval, d.cfg.SampleInterval, d.cfg.StallWindow = time.Second, time.Second, time.Second
	held := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "holder", 2)))
	wait := admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, "waiter", 2)))
	if wait.State != "queued" {
		t.Fatal(wait.State)
	}
	c := d.admissionTickets[held.ID].participant
	host := &repeatedJobCPUSampler{end: now}
	d.sampler = host
	d.refreshHostSample(false)
	first := c.lastCPU
	host.repeated = true
	now = now.Add(time.Second)
	d.refreshHostSample(false)
	d.stallTick()
	if !c.lastCPU.Equal(first) || !c.lowSince.Equal(first) || c.stalled {
		t.Fatalf("repeated endpoint advanced or erased the evidence: %+v", c)
	}
	host.repeated = false
	host.end = now
	d.refreshHostSample(false)
	d.stallTick()
	if !c.stalled {
		t.Fatal("new endpoint did not cover the idle interval")
	}
	host.repeated = true
	now = now.Add(3 * time.Second)
	d.refreshHostSample(false)
	d.stallTick()
	if c.stalled || !c.lastCPU.IsZero() {
		t.Fatal("expired endpoint retained the recovery recommendation")
	}
}
