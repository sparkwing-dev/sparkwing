package wingd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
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
		st, err := store.Open(t.Context(), dbPath)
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

type failNextAdmissionSave struct {
	*store.Store
	fail bool
}

func (s *failNextAdmissionSave) SaveMachineAdmissionWithArrivals(ctx context.Context, data []byte, arrivals map[string]uint64) error {
	if s.fail {
		s.fail = false
		return errors.New("disk unavailable")
	}
	return s.Store.SaveMachineAdmissionWithArrivals(ctx, data, arrivals)
}

func TestFailedFirstSaveOfARunLeavesItsRankFree(t *testing.T) {
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	persistence := &failNextAdmissionSave{Store: st}
	d := newHTTPAdmissionTest(t, persistence)
	job := func(run string) AdmissionHTTPRequest {
		return admissionTestInput(t, string(wingwire.NodeHostParticipant(run, "build")), 1)
	}
	persistence.fail = true
	if response := admissionHTTPCall(t, d, http.MethodPost, "/requests", job("x")); response.Code == http.StatusOK {
		t.Fatalf("admission succeeded although its save failed: %s", response.Body.String())
	}
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", job("y")))
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", job("x")))
	admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", job("z")))
	ranks := map[string]uint64{}
	for _, run := range []string{"x", "y", "z"} {
		if ranks[run], err = st.MachineRunArrival(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	if ranks["y"] == 0 || ranks["y"] >= ranks["x"] || ranks["x"] >= ranks["z"] {
		t.Fatalf("stored ranks %v, want distinct ranks in committed order y, x, z", ranks)
	}
}

type tenantAdmissionRuns struct{ *store.Tenant }

func (r tenantAdmissionRuns) IsRunTerminal(id wingwire.RunID) (bool, error) {
	if id.Remote() {
		return false, nil
	}
	if _, err := r.ReadRun(context.Background(), string(id)); err != nil {
		return false, err
	}
	terminal, err := r.TerminalRunIDs(context.Background(), []string{string(id)})
	return len(terminal) > 0, err
}

func (tenantAdmissionRuns) FinalizeCancelledRuns([]string, string) error { return nil }

func (tenantAdmissionRuns) Ready() error { return nil }

func queuedRunRestart(t *testing.T) (st *store.Store, waiting, held AdmissionHTTPState, restart func() (*Daemon, error)) {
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
	tenant, err := st.ForTeam(t.Context(), store.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	for number, id := range []string{"holder", "queued"} {
		insertAdmissionRun(t, st, id, number+1, "running", time.Time{})
	}
	budget := 2.0
	restart = func() (*Daemon, error) {
		d, err := New(Config{Home: t.TempDir(), Sampler: idleHostSampler(8), Budget: userconfig.Budget{Cores: budget}, AdmissionStore: st, Runs: tenantAdmissionRuns{tenant}, HeadroomFraction: -1})
		if err != nil {
			return nil, err
		}
		d.admissionProjection = make(chan admissionRunEvent, admissionProjectionCapacity)
		return d, d.initLedger()
	}
	d, err := restart()
	if err != nil {
		t.Fatal(err)
	}
	d.refreshHostSample(false)
	budget = 4
	held = admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, string(wingwire.NodeHostParticipant("holder", "build")), 2)))
	waiting = admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, string(wingwire.NodeHostParticipant("queued", "build")), 2)))
	if held.Grant == nil || waiting.Queued == nil {
		t.Fatal("expected one granted run and one queued run")
	}
	return st, waiting, held, restart
}

func insertAdmissionRun(t *testing.T, st *store.Store, id string, number int, status string, finished time.Time) {
	t.Helper()
	var finishedAt any
	if !finished.IsZero() {
		finishedAt = finished.UnixNano()
	}
	_, err := teststore.SQL(t, st).ExecContext(t.Context(), `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,git_branch,dispatch,intake_mode,created_principal,created_at,finished_at,log_retention_class,log_retention_days)
VALUES ('default',?,?,'example',?,?,'request',1,'gh:1','main','host','execute','account',1,?,'r30',30)`, id, number, status, []byte(`{}`), finishedAt)
	if err != nil {
		t.Fatal(err)
	}
}

func retireFinishedRuns(t *testing.T, st *store.Store, finished time.Time, ids ...string) {
	t.Helper()
	insertAdmissionRun(t, st, "newest-finished", 100, "success", finished.Add(time.Hour))
	op := st.AsOperator()
	retentionDays := int64(1)
	if _, err := op.UpdateStorageRetention(t.Context(), teststore.OperatorAuthorized(t, st, store.DefaultTeam), &retentionDays, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := op.MarkExpiredRuns(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	pending, err := op.PendingRetirements(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != len(ids) {
		t.Fatalf("retention marked %+v, want runs %v", pending, ids)
	}
	for _, retirement := range pending {
		if !slices.Contains(ids, retirement.RunID) {
			t.Fatalf("retention marked run %q, want only %v", retirement.RunID, ids)
		}
		for done := false; !done; {
			progress, err := op.RetireRun(t.Context(), retirement, nil)
			if err != nil {
				t.Fatal(err)
			}
			if progress.Waiting || progress.Busy {
				t.Fatalf("retirement stalled: %+v", progress)
			}
			done = progress.Done
		}
	}
	for _, id := range ids {
		if rank, err := st.MachineRunArrival(t.Context(), id); err != nil || rank != 0 {
			t.Fatalf("retired run %q kept rank %d: %v", id, rank, err)
		}
	}
}

func TestStartupCancelsTheWaiterOfARunRetentionDeleted(t *testing.T) {
	st, waiting, held, restart := queuedRunRestart(t)
	finished := time.Now().Add(-72 * time.Hour)
	if _, err := teststore.SQL(t, st).ExecContext(t.Context(), `UPDATE runs SET status='failed',finished_at=? WHERE id='queued'`, finished.UnixNano()); err != nil {
		t.Fatal(err)
	}
	retireFinishedRuns(t, st, finished, "queued")

	d, err := restart()
	if err != nil {
		t.Fatalf("startup refused after retention deleted a queued run: %v", err)
	}
	for len(d.admissionProjection) > 0 {
		if ev := <-d.admissionProjection; ev.kind == "grant" {
			t.Fatalf("unexpected grant during restart: %s", ev.holder)
		}
	}
	if ticket := d.admissionTickets[waiting.ID]; ticket.Active || ticket.Result.Grant != nil || ticket.Result.Cancel == nil {
		t.Fatalf("retired run's waiter = %+v, want cancelled without a grant", ticket.Result)
	}
	if ticket := d.admissionTickets[held.ID]; !ticket.Active || ticket.Result.Grant == nil {
		t.Fatalf("live run's grant = %+v, want kept", ticket.Result)
	}
	if _, err := restart(); err != nil {
		t.Fatalf("second startup after the cancellation: %v", err)
	}
}

func TestStartupRefusesALiveWaiterMissingItsRank(t *testing.T) {
	st, _, _, restart := queuedRunRestart(t)
	if _, err := teststore.SQL(t, st).ExecContext(t.Context(), `DELETE FROM local_machine_run_arrivals WHERE run_id='queued'`); err != nil {
		t.Fatal(err)
	}
	if _, err := restart(); err == nil {
		t.Fatal("startup accepted a live queued run missing its durable rank")
	}
}

// Two finished runs each hold a core and queue more work, the first run's request blocking the second's. Neither
// removing the first request nor releasing a lease may grant the second, whether retention deleted the runs or not
// and whether the budget shrank, held or grew.
func TestStartupNeverGrantsAWaiterOfAnObsoleteRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		retired bool
		budget  float64
		sweep   bool
	}{
		{name: "retired runs, budget shrinks", retired: true, budget: 2},
		{name: "retired runs, budget holds", retired: true, budget: 3},
		{name: "retired runs, budget grows", retired: true, budget: 4},
		{name: "finished runs, budget shrinks", budget: 2},
		{name: "finished runs, budget holds", budget: 3},
		{name: "finished runs, budget grows", budget: 4},
		{name: "periodic sweep before restart", budget: 3, sweep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := st.Close(); err != nil {
					t.Error(err)
				}
			})
			tenant, err := st.ForTeam(t.Context(), store.DefaultTeam)
			if err != nil {
				t.Fatal(err)
			}
			for number, id := range []string{"r1", "r2", "live"} {
				insertAdmissionRun(t, st, id, number+1, "running", time.Time{})
			}
			budget := 3.0
			restart := func() *Daemon {
				t.Helper()
				d, err := New(Config{Home: t.TempDir(), Sampler: idleHostSampler(8), Budget: userconfig.Budget{Cores: budget}, AdmissionStore: st, Runs: tenantAdmissionRuns{tenant}, HeadroomFraction: -1})
				if err != nil {
					t.Fatal(err)
				}
				d.admissionProjection = make(chan admissionRunEvent, admissionProjectionCapacity)
				if err := d.initLedger(); err != nil {
					t.Fatalf("startup: %v", err)
				}
				return d
			}
			d := restart()
			d.refreshHostSample(false)
			job := func(run, node string, cores float64) AdmissionHTTPState {
				return admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, string(wingwire.NodeHostParticipant(run, node)), cores)))
			}
			obsolete := []AdmissionHTTPState{job("r1", "hold", 1), job("r2", "hold", 1), job("r1", "wait", 3), job("r2", "wait", 1)}
			live := job("live", "build", 1)
			if obsolete[0].Grant == nil || obsolete[1].Grant == nil || obsolete[2].Queued == nil || obsolete[3].Queued == nil || live.Queued == nil {
				t.Fatal("expected both runs to hold a core and every later request to queue behind the three-core one")
			}
			finished := time.Now().Add(-72 * time.Hour)
			if _, err := teststore.SQL(t, st).ExecContext(t.Context(), `UPDATE runs SET status='failed',finished_at=? WHERE id IN ('r1','r2')`, finished.UnixNano()); err != nil {
				t.Fatal(err)
			}
			if tc.retired {
				retireFinishedRuns(t, st, finished, "r1", "r2")
			}
			checkGrants := func(d *Daemon) {
				t.Helper()
				for len(d.admissionProjection) > 0 {
					ev := <-d.admissionProjection
					if ev.kind == "grant" && admission.SchedulingRunID(wingwire.HolderRef(ev.holder)) != "live" {
						t.Fatalf("published a grant to %s after its run ended", ev.holder)
					}
				}
			}
			if tc.sweep {
				d.admissionProjection = make(chan admissionRunEvent, admissionProjectionCapacity)
				if err := d.sweepTerminalAdmission(t.Context()); err != nil {
					t.Fatal(err)
				}
				checkGrants(d)
			}

			budget = tc.budget
			for restartNumber := 1; restartNumber <= 2; restartNumber++ {
				d := restart()
				checkGrants(d)
				for _, state := range obsolete {
					ticket := d.admissionTickets[state.ID]
					if ticket == nil && restartNumber > 1 {
						continue
					}
					if ticket == nil {
						t.Fatalf("restart %d lost cancelled ticket %s", restartNumber, state.ID)
					}
					if ticket.Active || ticket.Result.Grant != nil || ticket.Result.Cancel == nil {
						t.Fatalf("restart %d left obsolete ticket %s as %+v, want cancelled without a grant", restartNumber, state.ID, ticket.Result)
					}
				}
				if ticket := d.admissionTickets[live.ID]; ticket == nil || !ticket.Active || ticket.Result.Grant == nil {
					t.Fatalf("restart %d did not grant the live waiter %s", restartNumber, live.ID)
				}
				snap := d.ledger.Snapshot()
				if len(snap.Leases) != 1 || len(snap.Waiters) != 0 {
					t.Fatalf("restart %d ledger holds leases %+v and waiters %+v, want only the live run's lease", restartNumber, snap.Leases, snap.Waiters)
				}
			}
		})
	}
}

var errLiveRunsUnavailable = errors.New("store unavailable")

type failingLiveRuns struct{ tenantAdmissionRuns }

func (failingLiveRuns) LiveRunIDs(context.Context, []string) (map[string]bool, error) {
	return nil, errLiveRunsUnavailable
}

// Retention deleted one run that held and queued work and another that only held work before the controller's first
// start on indexed ranks. Both must leave without a grant or a seeded rank, while a live local run and a remote run
// keep the order their earliest requests gave them through that start and the next.
func TestFirstUpgradeWithdrawsRetiredRunsAndKeepsLiveOrder(t *testing.T) {
	st, err := teststore.Open(t, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	tenant, err := st.ForTeam(t.Context(), store.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	for number, id := range []string{"live", "retired", "holder-only"} {
		insertAdmissionRun(t, st, id, number+1, "running", time.Time{})
	}
	remote := string(wingwire.RemoteRunID("https://remote.test", "far"))
	policy := AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()}
	budget := 3.0
	start := func(runs RunStore) (*Daemon, error) {
		d, err := New(Config{Home: t.TempDir(), Sampler: idleHostSampler(8), Budget: userconfig.Budget{Cores: budget}, AdmissionStore: st, AdmissionPolicy: &policy, Runs: runs, HeadroomFraction: -1})
		if err != nil {
			t.Fatal(err)
		}
		d.admissionProjection = make(chan admissionRunEvent, admissionProjectionCapacity)
		return d, d.initLedger()
	}
	d, err := start(tenantAdmissionRuns{tenant})
	if err != nil {
		t.Fatal(err)
	}
	d.refreshHostSample(false)
	job := func(run, node string, cores float64) AdmissionHTTPState {
		return admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", admissionTestInput(t, string(wingwire.NodeHostParticipant(run, node)), cores)))
	}
	running := job("live", "first", 1)
	obsolete := []AdmissionHTTPState{job("retired", "hold", 1), job("holder-only", "hold", 1)}
	remoteWait := job(remote, "build", 2)
	obsolete = append(obsolete, job("retired", "wait", 1))
	liveNext, liveLast := job("live", "next", 2), job("live", "last", 2)
	if running.Grant == nil || obsolete[0].Grant == nil || obsolete[1].Grant == nil || remoteWait.Queued == nil || obsolete[2].Queued == nil || liveNext.Queued == nil || liveLast.Queued == nil {
		t.Fatal("expected three one-core holders and every later request queued")
	}
	finished := time.Now().Add(-72 * time.Hour)
	if _, err := teststore.SQL(t, st).ExecContext(t.Context(), `UPDATE runs SET status='failed',finished_at=? WHERE id IN ('retired','holder-only')`, finished.UnixNano()); err != nil {
		t.Fatal(err)
	}
	retireFinishedRuns(t, st, finished, "retired", "holder-only")

	data, err := st.LoadMachineAdmission(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var legacy durableAdmission
	if err := json.Unmarshal(data, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.RunArrivalsIndexed = false
	for i := range legacy.Snapshot.Waiters {
		legacy.Snapshot.Waiters[i].RunArrival = 0
	}
	// safety: restore rejects a legacy queue unless it is in admission order, as it was before run ranks.
	slices.SortFunc(legacy.Snapshot.Waiters, func(a, b admission.WaiterState) int { return cmp.Compare(a.Admit, b.Admit) })
	if _, err := teststore.SQL(t, st).ExecContext(t.Context(), `DELETE FROM local_machine_run_arrivals`); err != nil {
		t.Fatal(err)
	}
	if data, err = json.Marshal(legacy); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveMachineAdmission(t.Context(), data); err != nil {
		t.Fatal(err)
	}

	if _, err := start(failingLiveRuns{tenantAdmissionRuns{tenant}}); !errors.Is(err, errLiveRunsUnavailable) {
		t.Fatalf("first upgrade without a liveness lookup returned %v, want the lookup failure", err)
	}
	if kept, err := st.LoadMachineAdmission(t.Context()); err != nil || string(kept) != string(data) {
		t.Fatalf("failed first upgrade changed the stored ledger: %v", err)
	}

	budget = 4
	var ranks map[string]uint64
	for restart := 1; restart <= 2; restart++ {
		d, err := start(tenantAdmissionRuns{tenant})
		if err != nil {
			t.Fatalf("restart %d: %v", restart, err)
		}
		var granted []string
		for len(d.admissionProjection) > 0 {
			if ev := <-d.admissionProjection; ev.kind == "grant" {
				granted = append(granted, ev.holder)
			}
		}
		if want := []string{string(wingwire.NodeHostParticipant("live", "next"))}; restart == 1 && !slices.Equal(granted, want) || restart == 2 && len(granted) != 0 {
			t.Fatalf("restart %d published grants %v", restart, granted)
		}
		for _, state := range obsolete {
			if ticket := d.admissionTickets[state.ID]; ticket == nil || ticket.Active || ticket.Result.Grant != nil || ticket.Result.Cancel == nil {
				t.Fatalf("restart %d kept retired run's request %s, want it cancelled without a grant", restart, state.ID)
			}
		}
		for _, state := range []AdmissionHTTPState{running, liveNext} {
			if ticket := d.admissionTickets[state.ID]; ticket == nil || !ticket.Active || ticket.Result.Grant == nil {
				t.Fatalf("restart %d dropped live grant %s", restart, state.ID)
			}
		}
		var waiting []string
		for _, w := range d.ledger.Snapshot().Waiters {
			waiting = append(waiting, w.RequestID)
		}
		if want := []string{string(wingwire.NodeHostParticipant("live", "last")), string(wingwire.NodeHostParticipant(remote, "build"))}; !slices.Equal(waiting, want) {
			t.Fatalf("restart %d queue %v, want %v", restart, waiting, want)
		}
		stored := map[string]uint64{}
		for _, run := range []string{"live", remote, "retired", "holder-only"} {
			if stored[run], err = st.MachineRunArrival(t.Context(), run); err != nil {
				t.Fatal(err)
			}
		}
		if stored["retired"] != 0 || stored["holder-only"] != 0 || stored["live"] == 0 || stored["live"] >= stored[remote] {
			t.Fatalf("restart %d stored ranks %v, want live before remote and none for retired runs", restart, stored)
		}
		if ranks != nil && !maps.Equal(ranks, stored) {
			t.Fatalf("second restart moved ranks from %v to %v", ranks, stored)
		}
		ranks = stored
	}
}

// A controller that ran the removed classic mode stored its queue in arrival order under an empty scheduling policy.
// Auto ranks that queue differently and can owe a waiter an immediate grant, so the first start must reorder and
// promote rather than refuse the stored state.
func TestQueueStoredByClassicModeRestoresUnderAuto(t *testing.T) {
	persistence := &admissionMemoryStore{}
	start := func(policy AdmissionPolicy) *Daemon {
		t.Helper()
		d, err := New(Config{Home: t.TempDir(), Sampler: idleHostSampler(8), AdmissionStore: persistence, AdmissionPolicy: &policy, HeadroomFraction: -1})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.initLedger(); err != nil {
			t.Fatal(err)
		}
		return d
	}
	arrivalOrder := admission.SchedulingPolicy{ClassWeight: map[admission.WorkloadClass]int{}}
	d := start(AdmissionPolicy{Mode: admission.ModeCustom, Scheduling: arrivalOrder})
	d.refreshHostSample(false)
	job := func(run, class string, cores float64) AdmissionHTTPState {
		input := admissionTestInput(t, string(wingwire.NodeHostParticipant(run, "build")), cores)
		input.Request.Class = class
		return admissionResponse(t, admissionHTTPCall(t, d, http.MethodPost, "/requests", input))
	}
	holder, batch := job("holder", "normal", 6), job("batch", "batch", 8)
	wide, hook := job("wide", "normal", 8), job("hook", "interactive", 2)
	if holder.Grant == nil || batch.Queued == nil || wide.Queued == nil || hook.Queued == nil {
		t.Fatal("expected one holder and three queued jobs")
	}
	var stored durableAdmission
	if err := json.Unmarshal(persistence.data, &stored); err != nil {
		t.Fatal(err)
	}
	stored.Snapshot.Scheduling = admission.SchedulingPolicy{}
	var err error
	if persistence.data, err = json.Marshal(stored); err != nil {
		t.Fatal(err)
	}
	for restart := range 2 {
		d = start(AdmissionPolicy{Mode: admission.ModeAuto, Scheduling: admission.AutoPolicy()})
		for _, granted := range []AdmissionHTTPState{holder, hook} {
			if ticket := d.admissionTickets[granted.ID]; ticket == nil || ticket.Result.Grant == nil {
				t.Fatalf("restart %d: ticket %s = %+v, want a grant", restart, granted.ID, ticket)
			}
		}
		var queued []string
		for _, w := range d.ledger.Snapshot().Waiters {
			queued = append(queued, string(wingwire.HolderRef(w.RequestID).RunID()))
		}
		if want := []string{"wide", "batch"}; !slices.Equal(queued, want) {
			t.Fatalf("restart %d: queue = %v, want %v in class order", restart, queued, want)
		}
	}
}
