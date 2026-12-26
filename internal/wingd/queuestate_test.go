package wingd_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/client"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

func TestQueueState_RankFromTheRequestOrdersARunsWaiters(t *testing.T) {
	home := shortHome(t)
	startDaemon(t, wingd.Config{Home: home, Version: "v1", Sampler: newFakeSampler(1, 64<<30)})
	mustAcquire(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{RunID: "holder", Resources: wingwire.HostResources{Cores: 1}})
	queue := func(job string, rank int64) {
		t.Helper()
		positions, result := acquireAsync(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{
			RunID: wingwire.NodeHostParticipant("run", job), Resources: wingwire.HostResources{Cores: 1}, Rank: rank,
		})
		waitQueued(t, positions, result)
	}
	queue("lint", 2)
	queue("compile", 9)

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(qs.Waiters) != 2 || qs.Waiters[0].Rank != 9 || qs.Waiters[1].Rank != 2 || qs.Waiters[1].RankYielded != 1 {
		t.Fatalf("waiters = %+v, want the rank-9 job first and the rank-2 job behind it with one position given", qs.Waiters)
	}
}

func TestQueueStateRefusedProbePreservesRankedWaiters(t *testing.T) {
	home := shortHome(t)
	startDaemon(t, wingd.Config{Home: home, Version: "v1", Sampler: newFakeSampler(1, 64<<30)})
	mustAcquire(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{RunID: "holder", Resources: wingwire.HostResources{Cores: 1}})
	for _, run := range []string{"first", "second"} {
		positions, result := acquireAsync(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{
			RunID: wingwire.NodeHostParticipant(run, "waiting"), Resources: wingwire.HostResources{Cores: 1}, Rank: 1,
		})
		waitQueued(t, positions, result)
	}
	probe := ensure(t, home, "v1")
	defer probe.Close()
	if lease, err := probe.Acquire(t.Context(), wingwire.AdmissionRequest{
		RunID: wingwire.NodeHostParticipant("first", "probe"), Resources: wingwire.HostResources{Cores: 1}, Rank: 9, NonBlocking: true,
	}, nil); err == nil {
		_ = lease.Release()
		t.Fatal("probe acquired a full machine")
	}
	qs, err := client.Query(t.Context(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(qs.Waiters) != 2 || qs.Waiters[0].RunID != "first" || qs.Waiters[1].RunID != "second" || qs.Waiters[0].RankYielded != 0 || qs.Waiters[1].RankYielded != 0 {
		t.Fatalf("refused probe changed the queue: %+v", qs.Waiters)
	}
}

func TestQueueState_HostPressureExplainsWait(t *testing.T) {
	home := shortHome(t)
	sampler := newFakeSampler(10, 64<<30)
	sampler.set(wingd.HostStat{TotalCores: 10, TotalMemoryBytes: 64 << 30, FreeMemoryBytes: 64 << 30, LoadAverage: 5.2, BusyCores: 5.2, LoadMeasured: true, CPUMeasured: true, MemoryMeasured: true})
	startDaemon(t, wingd.Config{Home: home, Version: "v1", Sampler: sampler})

	holderClient := ensure(t, home, "v1")
	mustAcquire(t, holderClient, wingwire.AdmissionRequest{
		RunID:     "holder",
		Resources: wingwire.HostResources{Cores: 1},
	})

	cl := ensure(t, home, "v1")
	positions, result := acquireAsync(t, cl, wingwire.AdmissionRequest{
		RunID:     "heavy",
		Resources: wingwire.HostResources{Cores: 5},
	})
	waitQueued(t, positions, result)

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	var cores *wingwire.ResourceState
	for i := range qs.Resources {
		if qs.Resources[i].Key == "cores" {
			cores = &qs.Resources[i]
		}
	}
	if cores == nil {
		t.Fatal("no cores resource row")
	}
	if cores.Reserved <= 0 || cores.External <= 0 {
		t.Fatalf("cores headroom = reserved %v external %v, want both positive", cores.Reserved, cores.External)
	}
	if cores.Available >= 5 {
		t.Fatalf("cores available = %v, want under the 5 the run needs (external load consumed it)", cores.Available)
	}
	if len(qs.Waiters) != 1 {
		t.Fatalf("waiters = %d, want 1", len(qs.Waiters))
	}
	reason := qs.Waiters[0].BlockingReason
	if !strings.Contains(reason, "needs") || !strings.Contains(reason, "available") || !strings.Contains(reason, "external load") {
		t.Fatalf("blocking reason = %q, want it to name needed, available, and external load", reason)
	}
}

func TestQueueState_PositiveGrantRestoresExternalPressureAccounting(t *testing.T) {
	home := shortHome(t)
	sampler := newFakeSampler(10, 16<<30)
	sampler.set(wingd.HostStat{
		TotalCores:       10,
		TotalMemoryBytes: 16 << 30,
		FreeMemoryBytes:  1 << 30,
		LoadAverage:      20,
		BusyCores:        20,
		LoadMeasured:     true,
		CPUMeasured:      true,
		MemoryMeasured:   true,
	})
	startDaemon(t, wingd.Config{Home: home, Version: "v1", Sampler: sampler})
	blocker := ensure(t, home, "v1")
	mustAcquire(t, blocker, wingwire.AdmissionRequest{RunID: "resource-holder", Resources: wingwire.HostResources{Cores: 0.1}})

	registration := ensure(t, home, "v1")
	mustAcquire(t, registration, wingwire.AdmissionRequest{RunID: "pipeline", SemaphoresOnly: true})

	participant := ensure(t, home, "v1")
	positions, result := acquireAsync(t, participant, wingwire.AdmissionRequest{
		RunID:        "pipeline/node-host/cHJlLXB1c2g",
		OwnerRunID:   "pipeline",
		DisplayRunID: "pipeline/pre-push",
		SubLease:     true,
		Resources:    wingwire.HostResources{Cores: 8, MemoryBytes: 2 << 30},
	})
	if q := waitQueued(t, positions, result); !strings.Contains(q.BlockingReason, "cores") || !strings.Contains(q.BlockingReason, "external load") {
		t.Fatalf("initial blocking reason = %q, want restored CPU pressure accounting", q.BlockingReason)
	}

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	w, ok := waiterByRun(qs, "pipeline")
	if !ok {
		t.Fatal("pipeline participant not queued")
	}
	if len(w.WaitingOn) != 2 || w.WaitingOn[0] != "cores" || w.WaitingOn[1] != "memory" {
		t.Fatalf("waiting_on = %v, want [cores memory]", w.WaitingOn)
	}
	if !strings.Contains(w.BlockingReason, "cores") || !strings.Contains(w.BlockingReason, "external load") {
		t.Fatalf("queue blocking reason = %q, want restored CPU pressure accounting", w.BlockingReason)
	}
	var cores *wingwire.ResourceState
	for i := range qs.Resources {
		if qs.Resources[i].Key == "cores" {
			cores = &qs.Resources[i]
			break
		}
	}
	if cores == nil {
		t.Fatal("CPU resource row missing")
	}
	if cores.Available != 0 || cores.External <= 0 {
		t.Fatalf("raw CPU row = %+v, want measured pressure preserved", *cores)
	}
}

func TestQueueState_BlockingReasonExplainsChargeSource(t *testing.T) {
	home := shortHome(t)
	sampler := newFakeSampler(10, 64<<30)
	sampler.set(wingd.HostStat{TotalCores: 10, TotalMemoryBytes: 64 << 30, FreeMemoryBytes: 64 << 30, LoadAverage: 3.2, BusyCores: 3.2, LoadMeasured: true, CPUMeasured: true, MemoryMeasured: true})
	startDaemon(t, wingd.Config{Home: home, Version: "v1", Sampler: sampler})

	holderClient := ensure(t, home, "v1")
	mustAcquire(t, holderClient, wingwire.AdmissionRequest{
		RunID:      "holder",
		Resources:  wingwire.HostResources{MemoryBytes: 48 << 30},
		CostSource: wingwire.CostSourcePin,
	})

	cl := ensure(t, home, "v1")
	positions, result := acquireAsync(t, cl, wingwire.AdmissionRequest{
		RunID:       "heavy",
		Resources:   wingwire.HostResources{MemoryBytes: 8 << 30},
		CostSource:  wingwire.CostSourceMeasured,
		SampleCount: 12,
	})
	waitQueued(t, positions, result)

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	w, ok := waiterByRun(qs, "heavy")
	if !ok {
		t.Fatal("heavy run not queued")
	}
	if want := "measured sustained p95 over 12 runs"; !strings.Contains(w.BlockingReason, want) {
		t.Fatalf("blocking reason = %q, want it to contain %q", w.BlockingReason, want)
	}
	if w.CostRationale != "measured sustained p95 over 12 runs" {
		t.Fatalf("waiter CostRationale = %q, want measured phrase", w.CostRationale)
	}
	var holder *wingwire.Holder
	for i := range qs.Holders {
		if qs.Holders[i].RunID == "holder" {
			holder = &qs.Holders[i]
		}
	}
	if holder == nil {
		t.Fatal("holder not reported")
	}
	if holder.CostRationale != "explicit pin" {
		t.Fatalf("holder CostRationale = %q, want explicit pin", holder.CostRationale)
	}
}

func TestQueueState_ReportsBackfillProtection(t *testing.T) {
	home := shortHome(t)
	startDaemon(t, wingd.Config{Home: home, Version: "v1"})

	holderClient := ensure(t, home, "v1")
	mustAcquire(t, holderClient, wingwire.AdmissionRequest{
		RunID: "older-holder",
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: "weighted", Capacity: 8, Cost: 6, Policy: wingwire.PolicyQueue},
		},
	})

	heavyClient := ensure(t, home, "v1")
	positions, _ := acquireAsync(t, heavyClient, wingwire.AdmissionRequest{
		RunID: "heavy",
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: "weighted", Capacity: 8, Cost: 6, Policy: wingwire.PolicyQueue},
		},
	})
	waitForQueue(t, positions)

	lightClient := ensure(t, home, "v1")
	mustAcquire(t, lightClient, wingwire.AdmissionRequest{
		RunID: "light",
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: "weighted", Capacity: 8, Cost: 2, Policy: wingwire.PolicyQueue},
		},
	})

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	w, ok := waiterByRun(qs, "heavy")
	if !ok {
		t.Fatal("heavy run not queued")
	}
	if w.BackfillCount != 1 {
		t.Fatalf("backfill count = %d, want 1", w.BackfillCount)
	}
	if !strings.Contains(w.BlockingReason, "protected from further backfill after 1 younger grant") {
		t.Fatalf("blocking reason = %q, want protection explanation", w.BlockingReason)
	}
	if qs.Events == nil || qs.Events.Backfills != 1 || qs.Events.BackfillProtections != 1 {
		t.Fatalf("events = %+v, want one persisted backfill and protection transition", qs.Events)
	}
}

func TestQueueState_CarriesOwnerAndParticipantIdentity(t *testing.T) {
	home := shortHome(t)
	startDaemon(t, wingd.Config{Home: home, Version: "v1"})

	owner1 := mustAcquire(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{RunID: "run-1", SemaphoresOnly: true})
	owner2 := mustAcquire(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{RunID: "run-2", SemaphoresOnly: true})
	holderClient := ensure(t, home, "v1")
	mustAcquire(t, holderClient, wingwire.AdmissionRequest{
		RunID:           "internal-holder",
		OwnerRunID:      "run-1",
		OwnerLeaseToken: owner1.Token,
		DisplayRunID:    "run-1/build",
		Resources:       wingwire.HostResources{MemoryBytes: 48 << 30},
	})

	waiterClient := ensure(t, home, "v1")
	positions, _ := acquireAsync(t, waiterClient, wingwire.AdmissionRequest{
		RunID:           "internal-waiter",
		OwnerRunID:      "run-2",
		OwnerLeaseToken: owner2.Token,
		DisplayRunID:    "run-2/test",
		Resources:       wingwire.HostResources{MemoryBytes: 8 << 30},
	})
	waitForQueue(t, positions)

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	var h wingwire.Holder
	for _, holder := range qs.Holders {
		if holder.ParticipantID == "internal-holder" {
			h = holder
		}
	}
	if h.RunID != "run-1" || h.ParticipantID != "internal-holder" || h.DisplayRunID != "run-1/build" {
		t.Fatalf("holder identity = %+v, want run_id run-1, participant internal-holder, display run-1/build", h)
	}
	if len(qs.Waiters) != 1 {
		t.Fatalf("waiters = %d, want 1: %+v", len(qs.Waiters), qs.Waiters)
	}
	w := qs.Waiters[0]
	if w.RunID != "run-2" || w.ParticipantID != "internal-waiter" || w.DisplayRunID != "run-2/test" {
		t.Fatalf("waiter identity = %+v, want run_id run-2, participant internal-waiter, display run-2/test", w)
	}
}

func waitForStalledHolder(
	t *testing.T,
	q *client.Client,
	proc *fakeProcSampler,
	description string,
	selectHolder func([]wingwire.Holder) (wingwire.Holder, bool),
) wingwire.Holder {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var last []wingwire.Holder
	for {
		_, changed := proc.observation()
		qs, err := q.QueueState(ctx)
		if err != nil {
			if ctx.Err() != nil {
				t.Fatalf("%s never flagged stalled: %+v", description, last)
			}
			t.Fatalf("queue state: %v", err)
		}
		last = qs.Holders
		if holder, ok := selectHolder(qs.Holders); ok && holder.Stalled {
			return holder
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("%s never flagged stalled: %+v", description, last)
		}
	}
}

func observeQueueStateFor(t *testing.T, q *client.Client, proc *fakeProcSampler, duration time.Duration, assert func(wingwire.QueueState)) {
	t.Helper()
	started, _ := proc.observation()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		at, changed := proc.observation()
		qs, err := q.QueueState(ctx)
		if err != nil {
			t.Fatalf("queue state: %v", err)
		}
		assert(qs)
		if at.Sub(started) >= duration {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatal("process sampler stopped before the observation window completed")
		}
	}
}

func TestQueueState_RecoveryCommandUsesOwnerRunID(t *testing.T) {
	home := shortHome(t)
	proc := &fakeProcSampler{usage: map[int]wingd.ProcUsage{os.Getpid(): {}}}
	startDaemon(t, wingd.Config{
		Home:             home,
		Version:          "v1",
		Sampler:          newFakeSampler(4, 8<<30),
		HeadroomFraction: -1,
		ProcSampler:      proc,
		Now:              proc.now,
		StallInterval:    5 * time.Millisecond,
		StallWindow:      20 * time.Millisecond,
	})

	owner := mustAcquire(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{RunID: "run-1", SemaphoresOnly: true})
	holderClient := ensure(t, home, "v1")
	mustAcquire(t, holderClient, wingwire.AdmissionRequest{
		RunID:           "internal-holder",
		OwnerRunID:      "run-1",
		OwnerLeaseToken: owner.Token,
		DisplayRunID:    "run-1/build",
		PID:             os.Getpid(),
		Resources:       wingwire.HostResources{Cores: 1},
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: "deploy", Capacity: 1, Cost: 1, Policy: wingwire.PolicyQueue},
		},
	})

	waiterClient := ensure(t, home, "v1")
	positions, _ := acquireAsync(t, waiterClient, wingwire.AdmissionRequest{
		RunID:     "waiter",
		Resources: wingwire.HostResources{Cores: 1},
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: "deploy", Capacity: 1, Cost: 1, Policy: wingwire.PolicyQueue},
		},
	})
	waitForQueue(t, positions)

	q := ensure(t, home, "v1")
	target := waitForStalledHolder(t, q, proc, "idle holder", func(holders []wingwire.Holder) (wingwire.Holder, bool) {
		for _, holder := range holders {
			if holder.ParticipantID == "internal-holder" {
				return holder, true
			}
		}
		return wingwire.Holder{}, false
	})
	if got, want := target.Recovery, "sparkwing runs cancel --run run-1"; got != want {
		t.Fatalf("recovery = %q, want %q", got, want)
	}
}

func TestQueueState_DecodesNodeParticipantIdentity(t *testing.T) {
	home := shortHome(t)
	startDaemon(t, wingd.Config{Home: home, Version: "v1"})

	holderClient := ensure(t, home, "v1")
	mustAcquire(t, holderClient, wingwire.AdmissionRequest{
		RunID:     "run-1/node-host/YnVpbGQvc2hhcmQtMQ",
		Resources: wingwire.HostResources{MemoryBytes: 48 << 30},
	})

	waiterClient := ensure(t, home, "v1")
	positions, _ := acquireAsync(t, waiterClient, wingwire.AdmissionRequest{
		RunID:     "run-2/node-semaphore/dGVzdC9zaGFyZC0y",
		Resources: wingwire.HostResources{MemoryBytes: 8 << 30},
	})
	waitForQueue(t, positions)

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(qs.Holders) != 1 {
		t.Fatalf("holders = %d, want 1: %+v", len(qs.Holders), qs.Holders)
	}
	h := qs.Holders[0]
	if h.RunID != "run-1" || h.DisplayRunID != "run-1/build/shard-1" {
		t.Fatalf("holder identity = %+v, want decoded owner and node label", h)
	}
	if h.ParticipantID != "run-1/node-host/YnVpbGQvc2hhcmQtMQ" {
		t.Fatalf("holder participant = %q, want encoded daemon key", h.ParticipantID)
	}
	if len(qs.Waiters) != 1 {
		t.Fatalf("waiters = %d, want 1: %+v", len(qs.Waiters), qs.Waiters)
	}
	w := qs.Waiters[0]
	if w.RunID != "run-2" || w.DisplayRunID != "run-2/test/shard-2" {
		t.Fatalf("waiter identity = %+v, want decoded owner and node label", w)
	}
	if w.ParticipantID != "run-2/node-semaphore/dGVzdC9zaGFyZC0y" {
		t.Fatalf("waiter participant = %q, want encoded daemon key", w.ParticipantID)
	}
}

func TestQueueState_ResourceRowsReconcile(t *testing.T) {
	home := shortHome(t)
	sampler := newFakeSampler(10, 64<<30)
	sampler.set(wingd.HostStat{TotalCores: 10, TotalMemoryBytes: 64 << 30, FreeMemoryBytes: 64 << 30, LoadAverage: 3.2, BusyCores: 3.2, LoadMeasured: true, CPUMeasured: true, MemoryMeasured: true})
	startDaemon(t, wingd.Config{Home: home, Version: "v1", Sampler: sampler})

	holderClient := ensure(t, home, "v1")
	mustAcquire(t, holderClient, wingwire.AdmissionRequest{
		RunID:     "holder",
		Resources: wingwire.HostResources{Cores: 1},
	})

	qs, err := client.Query(context.Background(), client.Options{Home: home, Version: "v1"})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	for _, r := range qs.Resources {
		if r.Key != "cores" && r.Key != "memory" {
			continue
		}
		balance := r.Capacity - r.Held - r.Reserved - r.External
		if r.Key == "cores" {
			balance = r.Capacity - r.Held - max(r.Reserved, r.External)
		}
		if diff := balance - r.Available; diff > 1e-6 || diff < -1e-6 {
			t.Fatalf("%s row does not reconcile: cap %v, held %v, reserved %v, external %v give %v, available %v",
				r.Key, r.Capacity, r.Held, r.Reserved, r.External, balance, r.Available)
		}
	}
}

type fakeProcSampler struct {
	mu      sync.Mutex
	usage   map[int]wingd.ProcUsage
	at      time.Time
	changed chan struct{}
}

func (f *fakeProcSampler) CPUUsage(pid int) (wingd.ProcUsage, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at = f.at.Add(10 * time.Millisecond)
	if f.changed != nil {
		close(f.changed)
	}
	f.changed = make(chan struct{})
	v, ok := f.usage[pid]
	return v, ok
}

func (f *fakeProcSampler) observation() (time.Time, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.at.IsZero() {
		f.at = time.Unix(1_700_000_000, 0)
	}
	if f.changed == nil {
		f.changed = make(chan struct{})
	}
	return f.at, f.changed
}

func (f *fakeProcSampler) now() time.Time {
	now, _ := f.observation()
	return now
}

func semHostReq(runID, pipeline string, pid int, key string) wingwire.AdmissionRequest {
	return wingwire.AdmissionRequest{
		RunID:     wingwire.HolderRef(runID),
		Pipeline:  pipeline,
		PID:       pid,
		Resources: wingwire.HostResources{Cores: 1},
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: key, Capacity: 1, Cost: 1, Policy: wingwire.PolicyQueue},
		},
	}
}

func waiterByRun(qs wingwire.QueueState, runID string) (wingwire.Waiter, bool) {
	for _, w := range qs.Waiters {
		if w.RunID == runID {
			return w, true
		}
	}
	return wingwire.Waiter{}, false
}

func TestQueueState_CarriesDaemonVersionAndUptime(t *testing.T) {
	home := shortHome(t)
	base := time.Unix(1_700_000_000, 0)
	var mu sync.Mutex
	elapsed := time.Duration(0)
	startDaemon(t, wingd.Config{
		Home:             home,
		Version:          "v9.9.9",
		HeadroomFraction: -1,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			elapsed += 250 * time.Millisecond
			return base.Add(elapsed)
		},
	})

	q := ensure(t, home, "v9.9.9")
	qs, err := q.QueueState(context.Background())
	if err != nil {
		t.Fatalf("queue state: %v", err)
	}
	if qs.DaemonVersion != "v9.9.9" {
		t.Errorf("DaemonVersion = %q, want v9.9.9", qs.DaemonVersion)
	}
	if qs.DaemonUptimeMS <= 0 {
		t.Errorf("DaemonUptimeMS = %d, want > 0", qs.DaemonUptimeMS)
	}
}

func writeContainerFixture(t *testing.T, cpuMax, memMax string) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join("proc", "self", "cgroup"), "0::/\n")
	write(filepath.Join("sys", "fs", "cgroup", "cpu.max"), cpuMax)
	write(filepath.Join("sys", "fs", "cgroup", "memory.max"), memMax)
	return root
}

func TestQueueState_ClampsCapacityToContainerLimit(t *testing.T) {
	home := shortHome(t)
	root := writeContainerFixture(t, "600000 100000", "6442450944")
	budget, err := userconfig.ParseBudget("4,4gb")
	if err != nil {
		t.Fatalf("parse budget: %v", err)
	}
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          newFakeSampler(24, 24<<30),
		ContainerRoot:    root,
		Budget:           budget,
		HeadroomFraction: -1,
	})

	q := ensure(t, home, "")
	qs, err := q.QueueState(context.Background())
	if err != nil {
		t.Fatalf("queue state: %v", err)
	}

	if qs.Container == nil {
		t.Fatal("Container nil; want the cgroup limit reported")
	}
	if qs.Container.Cores != 6 || qs.Container.HostCores != 24 {
		t.Errorf("Container cores = %v (host %v), want 6 (host 24)", qs.Container.Cores, qs.Container.HostCores)
	}
	if qs.Container.MemoryBytes != 6<<30 || qs.Container.HostMemoryBytes != 24<<30 {
		t.Errorf("Container memory = %d (host %d), want %d (host %d)",
			qs.Container.MemoryBytes, qs.Container.HostMemoryBytes, int64(6)<<30, int64(24)<<30)
	}
	if qs.Budget == nil || qs.Budget.MachineCores != 6 {
		t.Errorf("Budget.MachineCores = %v, want 6 (container-clamped, not host 24)", qs.Budget)
	}
	if qs.Budget != nil && qs.Budget.Cores != 4 {
		t.Errorf("Budget.Cores = %v, want 4 (clamps below container)", qs.Budget.Cores)
	}
	for _, r := range qs.Resources {
		if r.Key == "cores" && r.Capacity != 4 {
			t.Errorf("cores capacity = %v, want 4 (budget below container below host)", r.Capacity)
		}
	}
}

func TestQueueState_NoContainerWhenUnlimited(t *testing.T) {
	home := shortHome(t)
	root := writeContainerFixture(t, "max 100000", "max")
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          newFakeSampler(8, 8<<30),
		ContainerRoot:    root,
		HeadroomFraction: -1,
	})

	q := ensure(t, home, "")
	qs, err := q.QueueState(context.Background())
	if err != nil {
		t.Fatalf("queue state: %v", err)
	}
	if qs.Container != nil {
		t.Fatalf("Container = %+v, want nil (unlimited cgroup)", qs.Container)
	}
	for _, r := range qs.Resources {
		if r.Key == "cores" && r.Capacity != 8 {
			t.Errorf("cores capacity = %v, want host 8", r.Capacity)
		}
	}
}

func TestQueueState_ReportsHoldersWaitersPositionsAndPipelines(t *testing.T) {
	home := shortHome(t)
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          newFakeSampler(4, 8<<30),
		HeadroomFraction: -1,
	})

	holder := ensure(t, home, "")
	mustAcquire(t, holder, semHostReq("holder", "deployer", os.Getpid(), "deploy"))

	waiter := ensure(t, home, "")
	positions, _ := acquireAsync(t, waiter, semHostReq("waiter", "builder", os.Getppid(), "deploy"))
	waitForQueue(t, positions)

	q := ensure(t, home, "")
	qs, err := q.QueueState(context.Background())
	if err != nil {
		t.Fatalf("queue state: %v", err)
	}

	if got := resourceHeld(qs, "deploy"); got != 1 {
		t.Fatalf("deploy held %v, want 1 (matches the one holder)", got)
	}
	if got := resourceHeld(qs, "cores"); got != 1 {
		t.Fatalf("cores held %v, want 1", got)
	}

	if len(qs.Holders) != 1 {
		t.Fatalf("holders = %+v, want exactly the deploy holder", qs.Holders)
	}
	h := qs.Holders[0]
	if h.RunID != "holder" || h.Pipeline != "deployer" {
		t.Fatalf("holder identity = %q/%q, want holder/deployer", h.RunID, h.Pipeline)
	}
	if len(h.Semaphores) != 1 || h.Semaphores[0] != "deploy" {
		t.Fatalf("holder semaphores = %v, want [deploy]", h.Semaphores)
	}
	if h.Stalled {
		t.Fatalf("a fresh holder must not be flagged stalled")
	}

	w, ok := waiterByRun(qs, "waiter")
	if !ok {
		t.Fatalf("waiter not present in queue: %+v", qs.Waiters)
	}
	if w.Position != 1 {
		t.Fatalf("waiter position = %d, want 1 (only waiter)", w.Position)
	}
	if w.Pipeline != "builder" {
		t.Fatalf("waiter pipeline = %q, want builder", w.Pipeline)
	}
	if len(w.WaitingOn) == 0 || w.WaitingOn[0] != "deploy" {
		t.Fatalf("waiter waiting_on = %v, want [deploy] (the full semaphore)", w.WaitingOn)
	}
}

func TestQueueState_FlagsStalledHolderWithRecoveryCommand(t *testing.T) {
	home := shortHome(t)
	proc := &fakeProcSampler{usage: map[int]wingd.ProcUsage{os.Getpid(): {}}}
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          newFakeSampler(4, 8<<30),
		HeadroomFraction: -1,
		ProcSampler:      proc,
		Now:              proc.now,
		StallInterval:    5 * time.Millisecond,
		StallWindow:      20 * time.Millisecond,
	})

	holder := ensure(t, home, "")
	mustAcquire(t, holder, semHostReq("wedged", "stuck", os.Getpid(), "deploy"))

	waiter := ensure(t, home, "")
	positions, _ := acquireAsync(t, waiter, semHostReq("waiting", "builder", os.Getppid(), "deploy"))
	waitForQueue(t, positions)

	q := ensure(t, home, "")
	target := waitForStalledHolder(t, q, proc, "idle holder", func(holders []wingwire.Holder) (wingwire.Holder, bool) {
		if len(holders) != 1 {
			return wingwire.Holder{}, false
		}
		return holders[0], true
	})
	if target.Recovery != "sparkwing runs cancel --run wedged" {
		t.Fatalf("recovery command = %q, want the non-destructive cancel", target.Recovery)
	}
}

func TestQueueState_AdmissionWaitingParentIsNotStalled(t *testing.T) {
	home := shortHome(t)
	proc := &fakeProcSampler{usage: map[int]wingd.ProcUsage{
		os.Getpid():  {Fraction: 0.9},
		os.Getppid(): {},
	}}
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          newFakeSampler(1, 8<<30),
		HeadroomFraction: -1,
		ProcSampler:      proc,
		Now:              proc.now,
		StallInterval:    5 * time.Millisecond,
		StallWindow:      20 * time.Millisecond,
	})

	hostClient := ensure(t, home, "")
	mustAcquire(t, hostClient, wingwire.AdmissionRequest{
		RunID:     "host-holder",
		PID:       os.Getpid(),
		Resources: wingwire.HostResources{Cores: 1},
	})

	parentClient := ensure(t, home, "")
	mustAcquire(t, parentClient, wingwire.AdmissionRequest{
		RunID:          "pipeline-run",
		PID:            os.Getppid(),
		SemaphoresOnly: true,
		Semaphores: []wingwire.SemaphoreClaim{
			{Name: "gate", Capacity: 1, Cost: 1, Policy: wingwire.PolicyQueue},
		},
	})

	nodeClient := ensure(t, home, "")
	positions, _ := acquireAsync(t, nodeClient, wingwire.AdmissionRequest{
		RunID:        "pipeline-run/node-host/YnVpbGQ",
		OwnerRunID:   "pipeline-run",
		DisplayRunID: "pipeline-run/build",
		PID:          os.Getppid(),
		Resources:    wingwire.HostResources{Cores: 1},
		SubLease:     true,
	})
	waitForQueue(t, positions)

	q := ensure(t, home, "")
	observeQueueStateFor(t, q, proc, 150*time.Millisecond, func(qs wingwire.QueueState) {
		if len(qs.Holders) != 2 || len(qs.Waiters) != 1 {
			t.Fatalf("queue rows = %d holders, %d waiters; want 2 and 1: %+v", len(qs.Holders), len(qs.Waiters), qs)
		}
		var parent *wingwire.Holder
		for i := range qs.Holders {
			if qs.Holders[i].RunID == "pipeline-run" {
				parent = &qs.Holders[i]
			}
		}
		if parent == nil {
			t.Fatal("orchestration parent missing")
		}
		if parent.Stalled || parent.Recovery != "" {
			t.Fatalf("admission-waiting parent has stalled recovery: %+v", parent)
		}
		if !parent.AdmissionWaiting {
			t.Fatalf("parent does not expose admission wait: %+v", parent)
		}
		wantParticipant := "pipeline-run/node-host/YnVpbGQ"
		if len(parent.ActiveWaiterParticipantIDs) != 1 || parent.ActiveWaiterParticipantIDs[0] != wantParticipant {
			t.Fatalf("active waiter participants = %v, want [%s]", parent.ActiveWaiterParticipantIDs, wantParticipant)
		}
		w := qs.Waiters[0]
		if w.RunID != "pipeline-run" || w.ParticipantID != wantParticipant || w.DisplayRunID != "pipeline-run/build" {
			t.Fatalf("waiter hierarchy = %+v", w)
		}
	})
}

func TestQueueState_BusyHolderIsNotStalled(t *testing.T) {
	home := shortHome(t)
	proc := &fakeProcSampler{usage: map[int]wingd.ProcUsage{os.Getpid(): {Fraction: 0.9}}}
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          newFakeSampler(4, 8<<30),
		HeadroomFraction: -1,
		ProcSampler:      proc,
		Now:              proc.now,
		StallInterval:    5 * time.Millisecond,
		StallWindow:      20 * time.Millisecond,
	})

	holder := ensure(t, home, "")
	mustAcquire(t, holder, semHostReq("busy", "worker", os.Getpid(), "deploy"))

	waiter := ensure(t, home, "")
	positions, _ := acquireAsync(t, waiter, semHostReq("waiting", "builder", os.Getppid(), "deploy"))
	waitForQueue(t, positions)

	q := ensure(t, home, "")
	observeQueueStateFor(t, q, proc, 150*time.Millisecond, func(qs wingwire.QueueState) {
		if len(qs.Holders) != 1 {
			t.Fatalf("holders = %+v, want one", qs.Holders)
		}
		if qs.Holders[0].Stalled {
			t.Fatalf("a busy holder must never be flagged stalled")
		}
	})
}

func TestQueueState_IdleDescendantTreeStillStalls(t *testing.T) {
	home := shortHome(t)
	proc := &fakeProcSampler{usage: map[int]wingd.ProcUsage{os.Getpid(): {HasDescendant: true}}}
	startDaemon(t, wingd.Config{
		Home:             home,
		Sampler:          newFakeSampler(4, 8<<30),
		HeadroomFraction: -1,
		ProcSampler:      proc,
		Now:              proc.now,
		StallInterval:    5 * time.Millisecond,
		StallWindow:      20 * time.Millisecond,
	})

	holder := ensure(t, home, "")
	mustAcquire(t, holder, semHostReq("idle-tree", "worker", os.Getpid(), "deploy"))

	waiter := ensure(t, home, "")
	positions, _ := acquireAsync(t, waiter, semHostReq("waiting", "builder", os.Getppid(), "deploy"))
	waitForQueue(t, positions)

	q := ensure(t, home, "")
	waitForStalledHolder(t, q, proc, "idle descendant tree", func(holders []wingwire.Holder) (wingwire.Holder, bool) {
		if len(holders) != 1 {
			return wingwire.Holder{}, false
		}
		return holders[0], true
	})
}

func TestQueueStateOnlyBlamesExternalCPUWhenItLimitsAdmission(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		busy, budget, held, free float64
		wantExternal             bool
	}{
		{"within reserve", 1.5, 0, 5, 3, false},
		{"at reserve", 2, 0, 5, 3, false},
		{"budget tighter than headroom", 3, 4, 3, 1, false},
		{"external load limits headroom", 4, 0, 5, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := shortHome(t)
			sampler := newFakeSampler(10, 64<<30)
			sampler.set(wingd.HostStat{
				TotalCores: 10, TotalMemoryBytes: 64 << 30, FreeMemoryBytes: 64 << 30,
				LoadAverage: tc.busy, BusyCores: tc.busy, LoadMeasured: true, CPUMeasured: true, MemoryMeasured: true,
			})
			startDaemon(t, wingd.Config{Home: home, Version: "v1", Sampler: sampler, Budget: userconfig.Budget{Cores: tc.budget}})
			mustAcquire(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{RunID: "holder", Resources: wingwire.HostResources{Cores: tc.held}})
			positions, result := acquireAsync(t, ensure(t, home, "v1"), wingwire.AdmissionRequest{RunID: "heavy", Resources: wingwire.HostResources{Cores: tc.free + 1}})
			queued := waitQueued(t, positions, result)
			qs, err := client.Query(t.Context(), client.Options{Home: home, Version: "v1"})
			if err != nil {
				t.Fatal(err)
			}
			if len(qs.Waiters) != 1 {
				t.Fatalf("waiters = %+v", qs.Waiters)
			}
			for _, reason := range []string{queued.BlockingReason, qs.Waiters[0].BlockingReason} {
				if !strings.Contains(reason, "available") || strings.Contains(reason, "external load") != tc.wantExternal {
					t.Errorf("blocking reason = %q, want external load reported = %t", reason, tc.wantExternal)
				}
			}
			var cores wingwire.ResourceState
			for _, r := range qs.Resources {
				if r.Key == "cores" {
					cores = r
				}
			}
			if cores.External != tc.busy || cores.Reserved != 2 || cores.Available != tc.free {
				t.Fatalf("cores = %+v, want %v external, 2 reserved, %v available", cores, tc.busy, tc.free)
			}
		})
	}
}
