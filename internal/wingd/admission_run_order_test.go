package wingd

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestQueuedLocalJobsKeepTheirRunsOrderBetweenJobs(t *testing.T) {
	for _, tc := range []struct{ name, older, newer string }{
		{"local", "older", "newer"},
		{"same run ID on different controllers", string(wingwire.RemoteRunID("https://one.test", "same")), string(wingwire.RemoteRunID("https://two.test", "same"))},
	} {
		t.Run(tc.name, func(t *testing.T) { verifyRunOrderAcrossJobs(t, tc.older, tc.newer) })
	}
}

func verifyRunOrderAcrossJobs(t *testing.T, earlierRun, laterRun string) {
	t.Helper()
	policy := AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	home := t.TempDir()
	dbPath := filepath.Join(home, "state.db")
	now := time.Now()
	open := func() (*Daemon, *store.Store) {
		t.Helper()
		st, err := store.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		d, err := New(Config{Home: home, Now: func() time.Time { return now }, Sampler: admissionTestSampler{}, AdmissionStore: st, AdmissionPolicy: &policy, HeadroomFraction: -1})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.initLedger(); err != nil {
			t.Fatal(err)
		}
		return d, st
	}
	d, st := open()
	job := func(run, node string) AdmissionHTTPState {
		t.Helper()
		return policyRequest(t, d, wingwire.AdmissionRequest{
			RunID:     wingwire.NodeHostParticipant(run, node),
			Resources: wingwire.HostResources{Cores: 2},
		})
	}
	older := job(earlierRun, "prepare")
	newer := job(laterRun, "prepare")
	if older.Grant == nil || newer.Queued == nil {
		t.Fatal("expected the older run to start and the newer run to wait")
	}
	policyRelease(t, d, older.ID)
	blocker := job("unrelated", "compile")
	policyRelease(t, d, newer.ID)
	if blocker.Queued == nil {
		t.Fatal("expected the unrelated job to wait before the newer run released")
	}

	now = now.Add(2 * terminalAdmissionRetention)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	d, st = open()
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	if d.admissionTickets[older.ID] != nil || d.admissionTickets[newer.ID] != nil {
		t.Fatal("receipt pruning left the earlier stages in memory")
	}
	newerReady := job(laterRun, "build")
	olderReady := job(earlierRun, "build")
	if newerReady.Queued == nil || olderReady.Queued == nil {
		t.Fatal("expected both build jobs to be waiting")
	}
	policyRelease(t, d, blocker.ID)
	leases := d.ledger.Snapshot().Leases
	if len(leases) != 1 || leases[0].RequestID != string(wingwire.NodeHostParticipant(earlierRun, "build")) {
		t.Fatalf("equal-score jobs should favor the earlier run: got leases %+v", leases)
	}
}

func TestUpgradeSeedsRunArrivalFromEarliestSurvivingRequest(t *testing.T) {
	s := &admissionMemoryStore{}
	d := newHTTPAdmissionTest(t, s)
	first := policyRequest(t, d, wingwire.AdmissionRequest{RunID: wingwire.NodeHostParticipant("same", "first"), Resources: wingwire.HostResources{Cores: 2}})
	second := policyRequest(t, d, wingwire.AdmissionRequest{RunID: wingwire.NodeHostParticipant("same", "next"), Resources: wingwire.HostResources{Cores: 2}})
	if first.Grant == nil || second.Queued == nil {
		t.Fatal("expected a lease and a waiter for one run")
	}
	var legacy durableAdmission
	if err := json.Unmarshal(s.data, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.RunArrivalsIndexed = false
	legacy.Snapshot.Waiters[0].RunArrival = 0
	var err error
	s.data, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	s.arrivals = nil
	restarted := newHTTPAdmissionTest(t, s)
	want := legacy.Snapshot.Leases[0].Admit
	if indexed, waiter := s.arrivals["same"], restarted.ledger.Snapshot().Waiters[0].RunArrival; indexed != want || waiter != want {
		t.Fatalf("indexed=%d queued=%d, want first surviving request %d", indexed, waiter, want)
	}
	delete(s.arrivals, "same")
	if err := restarted.initLedger(); err == nil {
		t.Fatal("startup accepted a queued run missing its durable arrival")
	}
}

func TestMachineServesBatchRunUnderContinuingCriticalArrivals(t *testing.T) {
	policy := AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	d, err := New(Config{Home: t.TempDir(), Sampler: admissionTestSampler{}, AdmissionStore: &admissionMemoryStore{}, AdmissionPolicy: &policy, HeadroomFraction: -1})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.initLedger(); err != nil {
		t.Fatal(err)
	}
	job := func(run, class string, priority int) AdmissionHTTPState {
		t.Helper()
		return policyRequest(t, d, wingwire.AdmissionRequest{RunID: wingwire.NodeHostParticipant(run, "compile"), Class: class, Priority: priority, Resources: wingwire.HostResources{Cores: 2}})
	}
	holder := job("first", "critical", 10)
	batch := job("waiting", "batch", 1)
	if holder.Grant == nil || batch.Queued == nil {
		t.Fatal("expected one running job and one batch waiter")
	}
	bound := int(policy.Scheduling.PriorityAgingAfter)
	for n := 1; n <= bound; n++ {
		next := job(fmt.Sprintf("high-%d", n), "critical", 10)
		if next.Queued == nil {
			t.Fatal("arriving critical job skipped the live lease")
		}
		policyRelease(t, d, holder.ID)
		if d.admissionTickets[batch.ID].Result.Grant != nil {
			if n == 1 {
				t.Fatal("batch job bypassed higher priority before aging")
			}
			return
		}
		holder = next
	}
	t.Fatalf("batch request still waiting after %d critical arrivals and core releases", bound)
}
