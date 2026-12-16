//go:build linux

package wingd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type failingAdmissionStore struct {
	MachineAdmissionStore
	fail bool
}

func (s *failingAdmissionStore) SaveMachineAdmissionWithArrivals(ctx context.Context, data []byte, arrivals map[string]uint64) error {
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

type enforcementCall struct {
	runID        string
	pid          int
	limiterReady bool
	committed    bool
}

type enforcingDaemonFixture struct {
	t     *testing.T
	d     *Daemon
	calls []enforcementCall
}

// safety: the limiter lives in a fixture cgroup tree and enforcement is recorded, never applied.
func startEnforcingDaemon(t *testing.T, cfg Config, birth func(int) (string, error)) *enforcingDaemonFixture {
	t.Helper()
	f := &enforcingDaemonFixture{t: t}
	cfg.Home = t.TempDir()
	cfg.ContainerRoot = writeCgroupV2(t, map[string]string{"cgroup.controllers": "cpu memory\n"})
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.processBirth = birth
	d.enforceHolder = func(pid int, runID string) {
		f.calls = append(f.calls, enforcementCall{runID: runID, pid: pid, limiterReady: d.cgroup != nil, committed: f.storedHolder(runID)})
	}
	f.d = d
	if err := d.initLedger(); err != nil {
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

func (f *enforcingDaemonFixture) state(id string) AdmissionHTTPState {
	f.t.Helper()
	return admissionResponse(f.t, admissionHTTPCall(f.t, f.d, http.MethodGet, "/requests/"+id, nil))
}

func (f *enforcingDaemonFixture) requireEnforced(runIDs ...string) {
	f.t.Helper()
	var got []string
	for _, call := range f.calls {
		got = append(got, call.runID)
		if !call.committed {
			f.t.Errorf("%s was enforced before its grant was stored", call.runID)
		}
		if !call.limiterReady {
			f.t.Errorf("%s was enforced before the limiter was ready", call.runID)
		}
	}
	if !slices.Equal(got, runIDs) {
		f.t.Fatalf("enforced %v, want %v", got, runIDs)
	}
}

func enforcingBudget(cores float64) userconfig.Budget {
	return userconfig.Budget{Cores: cores, Enforce: true}
}

func TestEnforcement_FailedSaveLeavesTheProcessAloneUntilTheRetryCommits(t *testing.T) {
	store := openAdmissionStateDB(t)
	f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(4)}, nil)
	f.d.refreshHostSample(false)

	if st := f.submit(admissionTestInput(t, "first", 1)); st.Grant == nil {
		t.Fatalf("first %q, want granted", st.State)
	}
	f.requireEnforced("first")

	store.fail = true
	if response := admissionHTTPCall(t, f.d, http.MethodPost, "/requests", admissionTestInput(t, "second", 1)); response.Code == http.StatusOK {
		t.Fatalf("admission succeeded while the store refused writes: %s", response.Body.String())
	}
	f.requireEnforced("first")

	store.fail = false
	if st := f.submit(admissionTestInput(t, "second", 1)); st.Grant == nil {
		t.Fatalf("retried second %q, want granted", st.State)
	}
	f.requireEnforced("first", "second")
}

func TestEnforcement_WithoutEnforceNeverTouchesAProcess(t *testing.T) {
	store := openAdmissionStateDB(t)
	f := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 4}}, nil)
	f.d.refreshHostSample(false)
	if st := f.submit(admissionTestInput(t, "holder", 1)); st.Grant == nil {
		t.Fatalf("holder %q, want granted", st.State)
	}
	if f.d.cgroup != nil || len(f.calls) != 0 {
		t.Fatalf("an unenforced budget created a limiter (%v) or enforced %v", f.d.cgroup != nil, f.calls)
	}
}

// safety: above pid_max, so it can stand for a reused root PID without naming a real process.
const reusedPID = 1<<22 + 7

func reusedRootBirth(t *testing.T) func(int) (string, error) {
	liveBirth := waitingBirth(t)
	return func(pid int) (string, error) {
		if pid == reusedPID {
			return "another process", nil
		}
		return liveBirth, nil
	}
}

func (f *enforcingDaemonFixture) moveRoot(ticketID string, pid int) {
	f.t.Helper()
	f.d.mu.Lock()
	defer f.d.mu.Unlock()
	f.d.admissionTickets[ticketID].Input.RootPID = pid
	if err := f.d.commitAdmissionLocked(); err != nil {
		f.t.Fatal(err)
	}
}

func TestInitLedger_EnforcesOnlyTheStillLivePromotionAfterTheLimiterIsReady(t *testing.T) {
	done := string(wingwire.NodeHostParticipant("done-run", "build"))
	ended := string(wingwire.NodeHostParticipant("ended-run", "build"))
	live := string(wingwire.NodeHostParticipant("live-run", "build"))
	store := openAdmissionStateDB(t)
	first := startEnforcingDaemon(t, Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2)}, nil)
	first.d.refreshHostSample(false)
	first.submit(admissionTestInput(t, done, 2))
	endedState := first.submit(admissionTestInput(t, ended, 2))
	liveState := first.submit(admissionTestInput(t, live, 2))
	if endedState.Queued == nil || liveState.Queued == nil {
		t.Fatalf("waiters %q and %q, want both queued behind the 2-core holder", endedState.State, liveState.State)
	}
	first.moveRoot(endedState.ID, reusedPID)

	// safety: releasing the finished run's lease promotes the next waiter before
	// the reaper sees that its root PID was reused.
	restarted := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2),
		Runs: &terminalAdmissionRuns{terminal: []string{"done-run"}},
	}, reusedRootBirth(t))
	restarted.requireEnforced(live)
	if restarted.calls[0].pid <= 0 || restarted.calls[0].pid == reusedPID {
		t.Fatalf("enforced pid %d, want the live holder's root", restarted.calls[0].pid)
	}

	again := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: enforcingBudget(2),
		Runs: &terminalAdmissionRuns{terminal: []string{"done-run"}},
	}, reusedRootBirth(t))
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
	store := openAdmissionStateDB(t)
	first := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 2, MemoryBytes: 8 << 30, Enforce: true},
	}, nil)
	first.d.refreshHostSample(false)
	first.submit(withMemory(admissionTestInput(t, holder, 1), 1<<30))
	goneState := first.submit(withMemory(admissionTestInput(t, gone, 2), 1<<30))
	liveState := first.submit(withMemory(admissionTestInput(t, live, 2), 1<<30))
	if goneState.Queued == nil || liveState.Queued == nil {
		t.Fatalf("waiters %q and %q, want both queued under a 2-core budget", goneState.State, liveState.State)
	}

	restarted := startEnforcingDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 4, MemoryBytes: 4 << 30, Enforce: true},
		Runs: &terminalAdmissionRuns{terminal: []string{"gone-run"}},
	}, nil)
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
