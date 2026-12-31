package wingd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sparkwing-dev/sparkwing/internal/procgroup"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/wingwire"
)

type resizeTestDaemon struct {
	t      *testing.T
	d      *Daemon
	store  *admissionMemoryStore
	grants map[string]int
}

func idleHostSampler(cores float64) *pairedHostSampler {
	return &pairedHostSampler{measured: true, stat: HostStat{
		TotalCores: cores, TotalMemoryBytes: 64 << 30, FreeMemoryBytes: 64 << 30, CPUMeasured: true,
	}}
}

func startResizeTestDaemon(t *testing.T, cfg Config, birth func(int) (string, error)) *resizeTestDaemon {
	t.Helper()
	r := &resizeTestDaemon{t: t, store: cfg.AdmissionStore.(*admissionMemoryStore), grants: map[string]int{}}
	cfg.Home = t.TempDir()
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.processBirth = birth
	// safety: commits publish grant run events only to a projection channel.
	d.admissionProjection = make(chan admissionRunEvent, admissionProjectionCapacity)
	r.d = d
	if err := d.initLedger(); err != nil {
		t.Fatalf("init ledger: %v", err)
	}
	return r
}

func (r *resizeTestDaemon) submit(holder string, cores float64) AdmissionHTTPState {
	r.t.Helper()
	return admissionResponse(r.t, admissionHTTPCall(r.t, r.d, http.MethodPost, "/requests", admissionTestInput(r.t, holder, cores)))
}

func (r *resizeTestDaemon) state(id string) AdmissionHTTPState {
	r.t.Helper()
	return admissionResponse(r.t, admissionHTTPCall(r.t, r.d, http.MethodGet, "/requests/"+id, nil))
}

func (r *resizeTestDaemon) deliveredGrants() map[string]int {
	for {
		select {
		case ev := <-r.d.admissionProjection:
			if ev.kind == "grant" {
				r.grants[ev.holder]++
			}
		default:
			return r.grants
		}
	}
}

func (r *resizeTestDaemon) leases(holder string) int {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	n := 0
	for _, lease := range r.d.ledger.Snapshot().Leases {
		if lease.RequestID == holder {
			n++
		}
	}
	return n
}

func (r *resizeTestDaemon) requireGrantedOnce(holder, id string) {
	r.t.Helper()
	if st := r.state(id); st.State != "granted" || st.Grant == nil {
		r.t.Fatalf("%s: state %q, want granted", holder, st.State)
	}
	if n := r.leases(holder); n != 1 {
		r.t.Fatalf("%s holds %d leases, want 1", holder, n)
	}
	if n := r.deliveredGrants()[holder]; n != 1 {
		r.t.Fatalf("%s: %d grants delivered, want 1", holder, n)
	}
	r.store.mu.Lock()
	data := r.store.data
	r.store.mu.Unlock()
	var stored durableAdmission
	if err := json.Unmarshal(data, &stored); err != nil {
		r.t.Fatal(err)
	}
	stateByHolder := map[string]string{}
	for _, ticket := range stored.Tickets {
		stateByHolder[string(ticket.Input.Request.RunID)] = ticket.Result.State
	}
	leases := 0
	for _, lease := range stored.Snapshot.Leases {
		if lease.RequestID == holder {
			leases++
		}
	}
	if leases != 1 || stateByHolder[holder] != "granted" {
		r.t.Fatalf("stored %s: %d leases, ticket %q, want 1 and granted", holder, leases, stateByHolder[holder])
	}
}

func TestCapacityRefresh_QuotaGrowthGrantsFittingWaiterOnce(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{"cpu.max": "200000 100000"})
	r := startResizeTestDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: &admissionMemoryStore{}, ContainerRoot: root,
	}, nil)
	r.d.refreshHostSample(false)
	r.submit("holder", 1)
	waiter := r.submit("waiter", 2)
	if waiter.Queued == nil {
		t.Fatalf("waiter %q, want queued behind the holder on 2 cores", waiter.State)
	}

	mustWrite(t, filepath.Join(root, "sys", "fs", "cgroup", "cpu.max"), "400000 100000")
	// safety: this sample raises headroom; only the capacity refresh raises the total.
	r.d.refreshHostSample(false)
	if st := r.state(waiter.ID); st.Queued == nil {
		t.Fatalf("waiter %q before the capacity refresh, want queued", st.State)
	}

	r.store.mu.Lock()
	r.store.fail = true
	r.store.mu.Unlock()
	r.d.refreshHostSample(true)
	if st := r.state(waiter.ID); st.Queued == nil || r.leases("waiter") != 0 || r.deliveredGrants()["waiter"] != 0 {
		t.Fatalf("failed commit kept the promotion: state %q, %d leases, %d grants", st.State, r.leases("waiter"), r.grants["waiter"])
	}

	r.store.mu.Lock()
	r.store.fail = false
	r.store.mu.Unlock()
	r.d.refreshHostSample(true)
	r.requireGrantedOnce("waiter", waiter.ID)
	if total := r.d.ledger.Snapshot().TotalMilliCores; total != 4000 {
		t.Fatalf("ledger total %d after the quota grew, want 4000", total)
	}

	r.d.refreshHostSample(false)
	r.d.refreshHostSample(true)
	r.requireGrantedOnce("waiter", waiter.ID)
}

func makeUnreadable(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestCapacityRefresh_UnreadableLimitKeepsTheLastCapacityAndSaysWhyOnce(t *testing.T) {
	root := writeCgroupV2(t, map[string]string{"cpu.max": "200000 100000"})
	var logs strings.Builder
	r := startResizeTestDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: &admissionMemoryStore{}, ContainerRoot: root,
		Budget: userconfig.Budget{CoresFraction: 0.5},
		Logf:   func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) },
	}, nil)
	r.d.refreshHostSample(true)
	samples := r.d.attribution.samples
	makeUnreadable(t, filepath.Join(root, "sys", "fs", "cgroup", "cpu.max"))
	for _, refreshCapacity := range []bool{true, false, true} {
		r.d.refreshHostSample(refreshCapacity)
	}
	if total := r.d.ledger.Snapshot().TotalMilliCores; total != 1000 {
		t.Errorf("capacity is %d after the limit became unreadable, want half of the container's 2000", total)
	}
	if r.d.attribution.samples != samples {
		t.Error("a host sample was used as if the container had no limit")
	}
	if text := logs.String(); strings.Count(text, "capacity stays at 1.0 cores") != 1 || strings.Count(text, "read container limit") != 1 {
		t.Errorf("want one line with the kept capacity and the cause:\n%s", text)
	}
}

func TestStartupFailsWhenAContainerLimitCannotBeRead(t *testing.T) {
	for _, limit := range []string{"cpu.max", "cpuset.cpus.effective", "memory.max"} {
		t.Run(limit, func(t *testing.T) {
			root := writeCgroupV2(t, map[string]string{limit: "1"})
			path := filepath.Join(root, "sys", "fs", "cgroup", limit)
			makeUnreadable(t, path)
			d, err := New(Config{Home: t.TempDir(), Sampler: idleHostSampler(8), AdmissionStore: &admissionMemoryStore{}, ContainerRoot: root})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.initLedger(); err == nil || !strings.Contains(err.Error(), path) || d.ledger != nil {
				t.Fatalf("startup = %v, ledger %v; want a refusal that names %s", err, d.ledger, path)
			}
		})
	}
}

const goneRoot = -7

func goneRootBirth(t *testing.T) func(int) (string, error) {
	liveBirth := waitingBirth(t)
	return func(pid int) (string, error) {
		if pid == goneRoot {
			return "", procgroup.ErrProcessAbsent
		}
		return liveBirth, nil
	}
}

func (r *resizeTestDaemon) orphan(ticketID string) {
	r.t.Helper()
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	r.d.admissionTickets[ticketID].Input.RootPID = goneRoot
	if err := r.d.commitAdmissionLocked(); err != nil {
		r.t.Fatal(err)
	}
}

func TestInitLedger_LargerBudgetGrantsLiveWaiterNotObsoleteOne(t *testing.T) {
	for _, test := range []struct {
		name  string
		runs  RunStore
		birth func(int) (string, error)
	}{
		{name: "owner process exited", birth: goneRootBirth(t)},
		{name: "owner run ended", runs: &terminalAdmissionRuns{terminal: []string{"gone-run"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			holder := string(wingwire.NodeHostParticipant("holder-run", "build"))
			gone := string(wingwire.NodeHostParticipant("gone-run", "build"))
			live := string(wingwire.NodeHostParticipant("live-run", "build"))
			store := &admissionMemoryStore{}
			first := startResizeTestDaemon(t, Config{
				Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 2},
			}, nil)
			first.d.refreshHostSample(false)
			first.submit(holder, 1)
			goneState := first.submit(gone, 2)
			liveState := first.submit(live, 2)
			if goneState.Queued == nil || liveState.Queued == nil {
				t.Fatalf("waiters %q and %q, want both queued under a 2-core budget", goneState.State, liveState.State)
			}
			if test.birth != nil {
				first.orphan(goneState.ID)
			}

			raised := Config{Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 4}, Runs: test.runs}
			restarted := startResizeTestDaemon(t, raised, test.birth)
			if n := restarted.deliveredGrants()[gone]; n != 0 {
				t.Fatalf("delivered %d grants to a waiter whose owner was gone", n)
			}
			if st := restarted.state(goneState.ID); st.State != "cancelled" || st.Grant != nil || restarted.leases(gone) != 0 {
				t.Fatalf("obsolete waiter: state %q, grant %v, %d leases", st.State, st.Grant != nil, restarted.leases(gone))
			}
			restarted.requireGrantedOnce(live, liveState.ID)

			again := startResizeTestDaemon(t, raised, test.birth)
			if grants := again.deliveredGrants(); len(grants) != 0 {
				t.Fatalf("a second restart delivered grants again: %v", grants)
			}
			if st := again.state(liveState.ID); st.State != "granted" || again.leases(live) != 1 {
				t.Fatalf("second restart: live waiter %q with %d leases", st.State, again.leases(live))
			}
		})
	}
}

func TestInitLedger_SmallerBudgetRefillsOnlyTheNewTotal(t *testing.T) {
	store := &admissionMemoryStore{}
	first := startResizeTestDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 4},
	}, nil)
	first.d.refreshHostSample(false)
	gone := first.submit("gone", 3)
	next := first.submit("next", 2)
	last := first.submit("last", 2)
	if gone.Grant == nil || next.Queued == nil || last.Queued == nil {
		t.Fatalf("states %q, %q, %q, want one grant and two waiters", gone.State, next.State, last.State)
	}
	first.orphan(gone.ID)

	restarted := startResizeTestDaemon(t, Config{
		Sampler: idleHostSampler(8), AdmissionStore: store, Budget: userconfig.Budget{Cores: 2},
	}, goneRootBirth(t))
	restarted.requireGrantedOnce("next", next.ID)
	if st := restarted.state(last.ID); st.Queued == nil || restarted.deliveredGrants()["last"] != 0 {
		t.Fatalf("last %q: the released 3 cores refilled past the 3-core total", st.State)
	}
	if total := restarted.d.ledger.Snapshot().TotalMilliCores; total != 3000 {
		t.Fatalf("ledger total %d, want 3000: the 2-core budget raised to the 3 cores held at startup", total)
	}
}
