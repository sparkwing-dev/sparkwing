//go:build linux

package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type failingAdmissionStore struct {
	MachineAdmissionStore
	fail        bool
	corruptLoad bool
	onSave      func(data []byte)
}

func (s *failingAdmissionStore) LoadMachineAdmission(ctx context.Context) ([]byte, error) {
	if s.corruptLoad {
		return []byte("{not json"), nil
	}
	return s.MachineAdmissionStore.LoadMachineAdmission(ctx)
}

func (s *failingAdmissionStore) SaveMachineAdmissionWithArrivals(ctx context.Context, data []byte, arrivals map[string]uint64) error {
	if s.onSave != nil {
		s.onSave(data)
	}
	if s.fail {
		return errors.New("disk unavailable")
	}
	return s.MachineAdmissionStore.SaveMachineAdmissionWithArrivals(ctx, data, arrivals)
}

func openAdmissionStateDB(t *testing.T) *failingAdmissionStore {
	t.Helper()
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	return &failingAdmissionStore{MachineAdmissionStore: st}
}

// safety: every PID this hands out is above pid_max, so no real process can be named.
type simulatedProcesses struct {
	t       *testing.T
	births  map[int]string
	failing map[int]bool
	next    int
	spawned int
}

func newSimulatedProcesses(t *testing.T) *simulatedProcesses {
	return &simulatedProcesses{t: t, births: map[int]string{os.Getpid(): waitingBirth(t)}, failing: map[int]bool{}, next: 1 << 22}
}

func (p *simulatedProcesses) spawn() int {
	p.next++
	p.replace(p.next)
	return p.next
}

func (p *simulatedProcesses) replace(pid int) {
	p.spawned++
	p.births[pid] = fmt.Sprintf("simulated birth %d", p.spawned)
}

func (p *simulatedProcesses) exit(pid int) { delete(p.births, pid) }

func (p *simulatedProcesses) birth(pid int) (string, error) {
	if p.failing[pid] {
		return "", errors.New("permission denied")
	}
	if birth, ok := p.births[pid]; ok {
		return birth, nil
	}
	return "", procgroup.ErrProcessAbsent
}

type enforcementCall struct {
	runID        string
	pid          int
	limiterReady bool
	committed    bool
}

type enforcingDaemonFixture struct {
	t       *testing.T
	d       *Daemon
	procs   *simulatedProcesses
	calls   []enforcementCall
	delayed []func()
}

// safety: the limiter lives in a fixture cgroup tree, every root is simulated and enforcement is only recorded.
func bootEnforcingDaemon(t *testing.T, cfg Config, procs *simulatedProcesses) (*enforcingDaemonFixture, error) {
	t.Helper()
	f := &enforcingDaemonFixture{t: t, procs: procs}
	if cfg.Home == "" {
		cfg.Home = t.TempDir()
	}
	if cfg.ContainerRoot == "" {
		cfg.ContainerRoot = writeCgroupV2(t, map[string]string{"cgroup.controllers": "cpu memory\n"})
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.processBirth = procs.birth
	d.enforceLater = func(work func()) { f.delayed = append(f.delayed, work) }
	d.enforceHolder = func(pid int, runID string) {
		f.calls = append(f.calls, enforcementCall{runID: runID, pid: pid, limiterReady: d.cgroup != nil, committed: f.storedHolder(runID)})
	}
	f.d = d
	if err := d.initLedger(); err != nil {
		return f, err
	}
	d.startEnforcement()
	return f, nil
}

func startEnforcingDaemon(t *testing.T, cfg Config, procs *simulatedProcesses) *enforcingDaemonFixture {
	t.Helper()
	f, err := bootEnforcingDaemon(t, cfg, procs)
	if err != nil {
		t.Fatalf("init ledger: %v", err)
	}
	return f
}

func (f *enforcingDaemonFixture) storedHolder(runID string) bool {
	data, err := f.d.admissionStore.LoadMachineAdmission(context.Background())
	if err != nil || len(data) == 0 {
		return false
	}
	var stored durableAdmission
	if err := json.Unmarshal(data, &stored); err != nil {
		f.t.Errorf("decode stored admission: %v", err)
		return false
	}
	return slices.ContainsFunc(stored.Snapshot.Leases, func(lease admission.LeaseState) bool { return lease.RequestID == runID })
}

func (f *enforcingDaemonFixture) submit(input AdmissionHTTPRequest) AdmissionHTTPState {
	f.t.Helper()
	return admissionResponse(f.t, admissionHTTPCall(f.t, f.d, http.MethodPost, "/requests", input))
}

func (f *enforcingDaemonFixture) release(id string) {
	f.t.Helper()
	admissionResponse(f.t, admissionHTTPCall(f.t, f.d, http.MethodDelete, "/requests/"+id, nil))
}

func (f *enforcingDaemonFixture) state(id string) AdmissionHTTPState {
	f.t.Helper()
	return admissionResponse(f.t, admissionHTTPCall(f.t, f.d, http.MethodGet, "/requests/"+id, nil))
}

// safety: moving each root to a simulated process keeps the test process out of every later birth check.
func (f *enforcingDaemonFixture) simulate(ticketID string) int {
	f.t.Helper()
	pid := f.procs.spawn()
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	ticket := f.d.admissionTickets[ticketID]
	ticket.Input.RootPID = pid
	ticket.Input.ProcessBirth = f.procs.births[pid]
	if ticket.participant != nil {
		ticket.participant.pid = pid
	}
	if err := f.d.commitAdmissionLocked(); err != nil {
		f.t.Fatal(err)
	}
	return pid
}

func (f *enforcingDaemonFixture) runDelayedWorkers() {
	work := f.delayed
	f.delayed = nil
	for _, run := range work {
		run()
	}
}

func (f *enforcingDaemonFixture) requireEnforced(runIDs ...string) {
	f.t.Helper()
	f.runDelayedWorkers()
	var got []string
	for _, call := range f.calls {
		got = append(got, call.runID)
		if !call.committed {
			f.t.Errorf("%s was enforced before its grant was stored", call.runID)
		}
		if !call.limiterReady {
			f.t.Errorf("%s was enforced before the limiter was ready", call.runID)
		}
		if _, simulated := f.procs.births[call.pid]; !simulated || call.pid == os.Getpid() {
			f.t.Errorf("%s was enforced on pid %d, which is not its simulated root", call.runID, call.pid)
		}
	}
	if !slices.Equal(got, runIDs) {
		f.t.Fatalf("enforced %v, want %v", got, runIDs)
	}
}

func enforcingBudget(cores float64) userconfig.Budget {
	return userconfig.Budget{Cores: cores, Enforce: true}
}

func (f *enforcingDaemonFixture) queueBehindHolder(waiters ...AdmissionHTTPRequest) (AdmissionHTTPState, []AdmissionHTTPState) {
	f.t.Helper()
	holder := f.submit(admissionTestInput(f.t, "holder", 2))
	if holder.Grant == nil {
		f.t.Fatalf("holder %q, want granted", holder.State)
	}
	f.simulate(holder.ID)
	var queued []AdmissionHTTPState
	for _, input := range waiters {
		st := f.submit(input)
		if st.Queued == nil {
			f.t.Fatalf("%s %q, want queued behind the holder", input.RequestKey, st.State)
		}
		f.simulate(st.ID)
		queued = append(queued, st)
	}
	f.runDelayedWorkers()
	f.calls = nil
	return holder, queued
}

func TestEnforcement_FailedSaveLeavesTheProcessAloneUntilTheRetryCommits(t *testing.T) {
	store := openAdmissionStateDB(t)
	f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, newSimulatedProcesses(t))
	f.d.refreshHostSample(false)
	holder, queued := f.queueBehindHolder(admissionTestInput(t, "waiter", 2))

	store.fail = true
	if response := admissionHTTPCall(t, f.d, http.MethodDelete, "/requests/"+holder.ID, nil); response.Code == http.StatusOK {
		t.Fatalf("release succeeded while the store refused writes: %s", response.Body.String())
	}
	f.requireEnforced()

	store.fail = false
	f.release(holder.ID)
	if st := f.state(queued[0].ID); st.Grant == nil {
		t.Fatalf("waiter %q after the retried release, want granted", st.State)
	}
	f.requireEnforced("waiter")
}

func TestEnforcement_WithoutEnforceNeverTouchesAProcess(t *testing.T) {
	store := openAdmissionStateDB(t)
	f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 2}}, newSimulatedProcesses(t))
	f.d.refreshHostSample(false)
	holder, _ := f.queueBehindHolder(admissionTestInput(t, "waiter", 2))
	f.release(holder.ID)
	if f.d.cgroup != nil || len(f.delayed) != 0 || len(f.calls) != 0 {
		t.Fatalf("an unenforced budget created a limiter (%v), queued %d workers or enforced %v", f.d.cgroup != nil, len(f.delayed), f.calls)
	}
}

func TestEnforcement_OnlyTheSupersedingWaiterOfAnExclusiveSemaphoreIsLimited(t *testing.T) {
	exclusive := func(name string, policy wingwire.Policy) AdmissionHTTPRequest {
		input := admissionTestInput(t, name, 1)
		input.Request.Semaphores = []wingwire.SemaphoreClaim{{Name: "exclusive", Capacity: 1, Cost: 1, Policy: policy}}
		return input
	}
	store := openAdmissionStateDB(t)
	f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, newSimulatedProcesses(t))
	f.d.refreshHostSample(false)
	holder, queued := f.queueBehindHolder(exclusive("first", wingwire.PolicyQueue), exclusive("superseder", wingwire.PolicyCancelOthers))

	f.release(holder.ID)
	first, superseder := f.state(queued[0].ID), f.state(queued[1].ID)
	if first.State != "evicted" || superseder.Grant == nil {
		t.Fatalf("after release first %q and superseder %q, want evicted and granted", first.State, superseder.State)
	}
	f.d.mu.Lock()
	_, retained := f.d.ledger.LeaseByID(f.d.admissionTickets[queued[0].ID].LeaseID)
	f.d.mu.Unlock()
	if !retained {
		t.Fatal("the superseded lease was not retained, so this does not exercise a superseded holder")
	}
	f.requireEnforced("superseder")
}

func TestEnforcement_DelayedWorkerActsOnlyOnAStillGrantedLiveRoot(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(f *enforcingDaemonFixture, waiter AdmissionHTTPState, pid int)
		enforced []string
	}{
		{name: "still granted", change: func(*enforcingDaemonFixture, AdmissionHTTPState, int) {}, enforced: []string{"waiter"}},
		{name: "released", change: func(f *enforcingDaemonFixture, waiter AdmissionHTTPState, _ int) { f.release(waiter.ID) }},
		{name: "root PID reused", change: func(f *enforcingDaemonFixture, _ AdmissionHTTPState, pid int) { f.procs.replace(pid) }},
		{name: "root exited", change: func(f *enforcingDaemonFixture, _ AdmissionHTTPState, pid int) { f.procs.exit(pid) }},
		{name: "root unreadable", change: func(f *enforcingDaemonFixture, _ AdmissionHTTPState, pid int) { f.procs.failing[pid] = true }},
		{name: "cancelled with its measurement retained", change: func(f *enforcingDaemonFixture, waiter AdmissionHTTPState, _ int) {
			f.d.mu.Lock()
			defer f.d.mu.Unlock()
			ticket := f.d.admissionTickets[waiter.ID]
			ticket.MeasurementPID = f.procs.spawn()
			ticket.MeasurementBirth = f.procs.births[ticket.MeasurementPID]
			ticket.participant.measurementPID, ticket.participant.measurementBirth = ticket.MeasurementPID, ticket.MeasurementBirth
			if err := f.d.cancelAdmissionRunLocked(string(ticket.Input.Request.RunID.RunID()), "run cancelled"); err != nil {
				f.t.Fatal(err)
			}
			if err := f.d.commitAdmissionLocked(); err != nil {
				f.t.Fatal(err)
			}
			if _, held := f.d.ledger.LeaseByID(ticket.LeaseID); !held || !ticket.Active || ticket.Result.State != "cancelled" {
				f.t.Fatalf("cancelled ticket active %v, state %q, lease held %v; want an active cancelled ticket still holding its lease", ticket.Active, ticket.Result.State, held)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openAdmissionStateDB(t)
			f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, newSimulatedProcesses(t))
			f.d.refreshHostSample(false)
			holder, queued := f.queueBehindHolder(admissionTestInput(t, "waiter", 2))
			f.release(holder.ID)
			if len(f.delayed) == 0 {
				t.Fatal("promoting the waiter queued no enforcement")
			}
			f.d.mu.Lock()
			pid := f.d.admissionTickets[queued[0].ID].Input.RootPID
			f.d.mu.Unlock()
			tc.change(f, queued[0], pid)
			f.requireEnforced(tc.enforced...)
		})
	}
}

func TestEnforcement_RootReplacedWhileTheGrantSavesIsSkipped(t *testing.T) {
	store := openAdmissionStateDB(t)
	f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, newSimulatedProcesses(t))
	f.d.refreshHostSample(false)
	holder, queued := f.queueBehindHolder(admissionTestInput(t, "waiter", 2))
	f.d.mu.Lock()
	pid := f.d.admissionTickets[queued[0].ID].Input.RootPID
	f.d.mu.Unlock()
	store.onSave = func([]byte) {
		store.onSave = nil
		f.procs.replace(pid)
	}
	f.release(holder.ID)
	f.d.mu.Lock()
	state := f.d.admissionTickets[queued[0].ID].Result.State
	f.d.mu.Unlock()
	if state != "granted" {
		t.Fatalf("waiter %q, want granted before the reaper sees the reused root", state)
	}
	f.requireEnforced()
}

func TestEnforcement_DelayedWorkerEnforcesAGrantRestoredByAnUnrelatedFailedSave(t *testing.T) {
	store := openAdmissionStateDB(t)
	f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, newSimulatedProcesses(t))
	f.d.refreshHostSample(false)
	holder, queued := f.queueBehindHolder(admissionTestInput(t, "waiter", 2))
	f.release(holder.ID)
	if len(f.delayed) == 0 {
		t.Fatal("promoting the waiter queued no enforcement")
	}
	f.d.mu.Lock()
	granted := f.d.admissionTickets[queued[0].ID].participant
	f.d.mu.Unlock()

	store.fail = true
	if response := admissionHTTPCall(t, f.d, http.MethodPost, "/requests", admissionTestInput(t, "unrelated", 1)); response.Code == http.StatusOK {
		t.Fatalf("unrelated request succeeded while the store refused writes: %s", response.Body.String())
	}
	store.fail = false
	f.d.mu.Lock()
	ticket := f.d.admissionTickets[queued[0].ID]
	restored, state := ticket.participant, ticket.Result.State
	f.d.mu.Unlock()
	if restored == granted || state != "granted" {
		t.Fatalf("after the rollback the waiter is %q on the same participant %v; want granted on a rebuilt participant", state, restored == granted)
	}
	f.requireEnforced("waiter")
}

func TestStartup_FailedFinalSaveLeavesTheReapedPromotionToTheNextStart(t *testing.T) {
	ended := string(wingwire.NodeHostParticipant("ended-run", "build"))
	live := string(wingwire.NodeHostParticipant("live-run", "build"))
	procs := newSimulatedProcesses(t)
	store := openAdmissionStateDB(t)
	first := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, procs)
	first.d.refreshHostSample(false)
	endedState := first.submit(admissionTestInput(t, ended, 2))
	liveState := first.submit(admissionTestInput(t, live, 2))
	if endedState.Grant == nil || liveState.Queued == nil {
		t.Fatalf("holder %q and waiter %q, want granted and queued", endedState.State, liveState.State)
	}
	procs.exit(first.simulate(endedState.ID))
	first.simulate(liveState.ID)

	// safety: the reaper promotes the live waiter before startup resizes to the larger budget, so failing only the
	// save that carries the 4-core total fails startup after the promotion and before reconciliation finishes.
	restart := Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(4)}
	store.onSave = func(data []byte) {
		var saved durableAdmission
		if err := json.Unmarshal(data, &saved); err != nil {
			t.Errorf("decode saved admission: %v", err)
		}
		store.fail = saved.Snapshot.TotalMilliCores == 4000
	}
	failed, err := bootEnforcingDaemon(t, restart, procs)
	if err == nil {
		t.Fatal("startup succeeded although its final save failed")
	}
	failed.requireEnforced()

	store.onSave, store.fail = nil, false
	restarted := startEnforcingDaemon(t, restart, procs)
	restarted.requireEnforced(live)
}

func TestStartup_FailedRestoreOrSaveLeavesLimitsAndProcessesAlone(t *testing.T) {
	for _, tc := range []struct {
		name       string
		breakStore func(*failingAdmissionStore)
	}{
		{name: "restore", breakStore: func(s *failingAdmissionStore) { s.corruptLoad = true }},
		{name: "save", breakStore: func(s *failingAdmissionStore) { s.fail = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := string(wingwire.NodeHostParticipant("done-run", "build"))
			live := string(wingwire.NodeHostParticipant("live-run", "build"))
			home := t.TempDir()
			root := writeCgroupV2(t, map[string]string{"cgroup.controllers": "cpu memory\n"})
			procs := newSimulatedProcesses(t)
			store := openAdmissionStateDB(t)
			first := startEnforcingDaemon(t, Config{Home: home, ContainerRoot: root, Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, procs)
			first.d.refreshHostSample(false)
			holder := first.submit(admissionTestInput(t, done, 2))
			waiter := first.submit(admissionTestInput(t, live, 2))
			if holder.Grant == nil || waiter.Queued == nil {
				t.Fatalf("holder %q and waiter %q, want granted and queued", holder.State, waiter.State)
			}
			first.simulate(holder.ID)
			first.simulate(waiter.ID)
			limits := first.d.cgroup.path
			before := readLimits(t, limits)

			restart := Config{
				Home: home, ContainerRoot: root, Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(4),
				Runs: &terminalAdmissionRuns{terminal: []string{"done-run"}},
			}
			tc.breakStore(store)
			failed, err := bootEnforcingDaemon(t, restart, procs)
			if err == nil {
				t.Fatal("startup succeeded with a broken store")
			}
			failed.runDelayedWorkers()
			if after := readLimits(t, limits); after != before || len(failed.calls) != 0 {
				t.Fatalf("failed startup changed limits %q to %q or enforced %v", before, after, failed.calls)
			}

			store.corruptLoad, store.fail = false, false
			restarted := startEnforcingDaemon(t, restart, procs)
			if after := readLimits(t, limits); after == before {
				t.Fatalf("limits stayed %q after a successful restart with a larger budget", after)
			}
			restarted.requireEnforced(live)
		})
	}
}

// safety: the limiter writes its files with the mode a real cgroup tree supplies, which in a fixture is 0.
func readLimits(t *testing.T, dir string) string {
	t.Helper()
	var limits []string
	for _, name := range []string{"cpu.max", "memory.max"} {
		path := filepath.Join(dir, name)
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		limits = append(limits, string(body))
	}
	return strings.Join(limits, " / ")
}

func TestInitLedger_EnforcesOnlyTheStillLivePromotionAfterTheLimiterIsReady(t *testing.T) {
	done := string(wingwire.NodeHostParticipant("done-run", "build"))
	ended := string(wingwire.NodeHostParticipant("ended-run", "build"))
	live := string(wingwire.NodeHostParticipant("live-run", "build"))
	procs := newSimulatedProcesses(t)
	store := openAdmissionStateDB(t)
	first := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, procs)
	first.d.refreshHostSample(false)
	doneState := first.submit(admissionTestInput(t, done, 2))
	endedState := first.submit(admissionTestInput(t, ended, 2))
	liveState := first.submit(admissionTestInput(t, live, 2))
	if endedState.Queued == nil || liveState.Queued == nil {
		t.Fatalf("waiters %q and %q, want both queued behind the 2-core holder", endedState.State, liveState.State)
	}
	first.simulate(doneState.ID)
	procs.replace(first.simulate(endedState.ID))
	first.simulate(liveState.ID)

	// safety: releasing the finished run's lease promotes the next waiter before
	// the reaper sees that its root PID was reused.
	restarted := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2),
		Runs: &terminalAdmissionRuns{terminal: []string{"done-run"}},
	}, procs)
	restarted.requireEnforced(live)

	again := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2),
		Runs: &terminalAdmissionRuns{terminal: []string{"done-run"}},
	}, procs)
	again.requireEnforced()
}

func TestInitLedger_MixedResizeNeverEnforcesTheCancelledWaiter(t *testing.T) {
	holder := string(wingwire.NodeHostParticipant("holder-run", "build"))
	gone := string(wingwire.NodeHostParticipant("gone-run", "build"))
	live := string(wingwire.NodeHostParticipant("live-run", "build"))
	withMemory := func(input AdmissionHTTPRequest, bytes int64) AdmissionHTTPRequest {
		input.Request.Resources.MemoryBytes = bytes
		return input
	}
	procs := newSimulatedProcesses(t)
	store := openAdmissionStateDB(t)
	first := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 2, MemoryBytes: 8 << 30, Enforce: true},
	}, procs)
	first.d.refreshHostSample(false)
	holderState := first.submit(withMemory(admissionTestInput(t, holder, 1), 1<<30))
	goneState := first.submit(withMemory(admissionTestInput(t, gone, 2), 1<<30))
	liveState := first.submit(withMemory(admissionTestInput(t, live, 2), 1<<30))
	if goneState.Queued == nil || liveState.Queued == nil {
		t.Fatalf("waiters %q and %q, want both queued under a 2-core budget", goneState.State, liveState.State)
	}
	for _, id := range []string{holderState.ID, goneState.ID, liveState.ID} {
		first.simulate(id)
	}

	restarted := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 4, MemoryBytes: 4 << 30, Enforce: true},
		Runs: &terminalAdmissionRuns{terminal: []string{"gone-run"}},
	}, procs)
	restarted.requireEnforced()
	if st := restarted.state(goneState.ID); st.State != "cancelled" {
		t.Fatalf("obsolete waiter %q, want cancelled", st.State)
	}
	// safety: the restored headroom still caps cores until the first host sample.
	restarted.d.refreshHostSample(false)
	restarted.requireEnforced(live)
	if snap := restarted.d.ledger.Snapshot(); snap.TotalMilliCores != 4000 || snap.TotalMemoryBytes != 4<<30 {
		t.Fatalf("ledger totals %d millicores and %d bytes, want the 4-core, 4 GiB budget", snap.TotalMilliCores, snap.TotalMemoryBytes)
	}
}
