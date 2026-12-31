package crons

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"

	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"

	"github.com/sparkwing-dev/sparkwing/internal/store"
)

type fakeLauncher struct {
	store      *store.Store
	mu         sync.Mutex
	launched   []string
	runIDs     []string
	nextRun    int
	active     map[string]bool
	pending    map[string]time.Time
	now        func() time.Time
	launchErr  error
	activeErr  error
	staleAfter []time.Duration
}

func newFakeLauncher(runIDs ...string) *fakeLauncher {
	return &fakeLauncher{runIDs: runIDs, active: map[string]bool{}, pending: map[string]time.Time{}, now: time.Now}
}

func (f *fakeLauncher) Launch(ctx context.Context, s store.CronSchedule, due time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.launchErr != nil {
		return "", f.launchErr
	}
	id := fmt.Sprintf("run-%d", f.nextRun+1)
	if f.nextRun < len(f.runIDs) {
		id = f.runIDs[f.nextRun]
	}
	if f.store != nil {
		if err := teststore.SeedRun(f.store, ctx, s.Team, store.Run{RunSummary: runstate.RunSummary{ID: id, Pipeline: s.Pipeline, Status: "pending", CreatedAt: f.now()}}); err != nil {
			return "", err
		}
	}
	f.nextRun++
	f.launched = append(f.launched, fmt.Sprintf("%s@%s", s.Pipeline, due.UTC().Format(time.RFC3339)))
	return id, nil
}

func (f *fakeLauncher) Active(_ context.Context, _ store.CronSchedule, runID string, staleAfter time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.staleAfter = append(f.staleAfter, staleAfter)
	if f.activeErr != nil {
		return false, f.activeErr
	}
	// safety: the real launcher counts an unclaimed run active only while it is
	// younger than staleAfter, and the wedge this fake reproduces lives there.
	if queued, ok := f.pending[runID]; ok {
		return f.now().Sub(queued) <= staleAfter, nil
	}
	return f.active[runID], nil
}

func (f *fakeLauncher) launches() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.launched...)
}

type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func at(t *testing.T, rfc string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, rfc)
	if err != nil {
		t.Fatalf("parse %q: %v", rfc, err)
	}
	return parsed
}

type harness struct {
	svc      *Service
	store    *store.Store
	launcher *fakeLauncher
	clock    *clock
	home     string
}

func newHarness(t *testing.T, now time.Time) *harness {
	t.Helper()
	home := t.TempDir()
	c := &clock{at: now}
	st, err := teststore.OpenExisting(t, filepath.Join(home, "state.db"), teststore.WithClock(c.now))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if cerr := st.Close(); cerr != nil {
			t.Errorf("close store: %v", cerr)
		}
	})
	launcher := newFakeLauncher()
	launcher.now = c.now
	launcher.store = st
	return &harness{
		svc: &Service{
			Operator:  st.AsOperator(),
			Schedules: teststore.ForTeam(t, st, store.DefaultTeam),
			Launcher:  launcher,
			Now:       c.now,
			Host:      "test-host",
			Version:   "test",
			LockPath:  filepath.Join(home, "crons.lock"),
			PinRoot:   filepath.Join(home, "crons"),
			ArmedBy:   "tester@test-host",
		},
		store: st, launcher: launcher, clock: c, home: home,
	}
}

func writeRepo(t *testing.T, name, pipelinesBody string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), name)
	dir := filepath.Join(root, ".sparkwing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	body := "pipelines:\n" + pipelinesBody
	if err := os.WriteFile(filepath.Join(dir, "sparkwing.yaml"), []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return root
}

const everyMinute = `  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "* * * * *"
          where: local
`

func TestScheduleIDIsStableAndScopedToTheCheckoutPipelineAndEntry(t *testing.T) {
	first := scheduleID("/repos/alpha", "nightly", "")
	if first != scheduleID("/repos/alpha", "nightly", "") {
		t.Fatal("ScheduleID is not stable for the same inputs")
	}
	if !strings.HasPrefix(first, scheduleIDPrefix) || len(first) != len(scheduleIDPrefix)+scheduleIDHexLen {
		t.Fatalf("ScheduleID shape %q", first)
	}
	if first != scheduleID("/repos/alpha", "nightly", store.CronScheduleDefaultName) {
		t.Fatal("the lone entry and the entry named default are not the same schedule")
	}
	if first == scheduleID("/repos/beta", "nightly", "") {
		t.Fatal("two checkouts share a schedule id")
	}
	if first == scheduleID("/repos/alpha", "weekly", "") {
		t.Fatal("two pipelines in one checkout share a schedule id")
	}
	if first == scheduleID("/repos/alpha", "nightly", "quick") {
		t.Fatal("a named entry shares the default entry's id")
	}
	if scheduleID("/repos/alpha", "nightly", "quick") == scheduleID("/repos/alpha", "nightly", "slow") {
		t.Fatal("two entries of one pipeline share a schedule id")
	}
	if scheduleID("/repos/a", "bc", "") == scheduleID("/repos/ab", "c", "") {
		t.Fatal("the separator does not separate the fields")
	}
	if scheduleID("/repos/a", "b", "cd") == scheduleID("/repos/a", "bc", "d") {
		t.Fatal("the separator does not separate the entry name")
	}
}

// safety: rows armed before entries carried names keep their ids, so this is
// the exact hash a v0.47.0 host wrote for that checkout and pipeline.
func TestScheduleIDOfADefaultEntryDidNotMove(t *testing.T) {
	if got := scheduleID("/repos/alpha", "nightly", ""); got != "crn_5c7401ef046c" {
		t.Fatalf("ScheduleID = %q; a moved id disarms every schedule armed before it", got)
	}
	if got := scheduleID("/repos/alpha", "nightly", "quick"); got != "crn_dbed746315e4" {
		t.Fatalf("ScheduleID of a named entry = %q", got)
	}
}

func TestDisplayNameCarriesTheEntryNameForEveryEntryButDefault(t *testing.T) {
	lone := store.CronSchedule{RepoPath: "/repos/alpha", Pipeline: "nightly"}
	if got := DisplayName(lone); got != "alpha/nightly" {
		t.Fatalf("DisplayName = %q", got)
	}
	lone.Name = store.CronScheduleDefaultName
	if got := DisplayName(lone); got != "alpha/nightly" {
		t.Fatalf("DisplayName of the default entry = %q", got)
	}
	named := store.CronSchedule{RepoPath: "/repos/alpha", Pipeline: "sweep", Name: "quick"}
	if got := DisplayName(named); got != "alpha/sweep/quick" {
		t.Fatalf("DisplayName of a named entry = %q", got)
	}
}

func TestDeclaredSchedulesReadsScheduleLists(t *testing.T) {
	root := writeRepo(t, "svc", `  - name: nightly
    entrypoint: Nightly
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
  - name: hourly
    entrypoint: Hourly
    on:
      schedule:
        - cron: "@hourly"
          where: local
          tz: America/Denver
          overlap: queue
          catch_up: 6h
  - name: manual
    entrypoint: Manual
`)
	declared, err := declaredSchedules(root)
	if err != nil {
		t.Fatalf("declaredSchedules: %v", err)
	}
	if len(declared) != 2 {
		t.Fatalf("declared %d schedules, want 2: %+v", len(declared), declared)
	}
	if declared[0].Pipeline != "nightly" || declared[0].Trigger.Cron != "0 3 * * *" {
		t.Errorf("unnamed schedule: %+v", declared[0])
	}
	if declared[0].Trigger.TZ != "" || declared[0].Trigger.OverlapPolicy() != store.CronOverlapSkip {
		t.Errorf("unnamed schedule should carry the defaults: %+v", declared[0].Trigger)
	}
	m := declared[1].Trigger
	if m.Cron != "@hourly" || m.TZ != "America/Denver" || m.Overlap != "queue" || m.CatchUp != "6h" {
		t.Errorf("configured schedule: %+v", m)
	}
	if declared[1].RepoPath != root {
		t.Errorf("RepoPath = %q, want %q", declared[1].RepoPath, root)
	}
}

func TestDeclaredSchedulesRefusesToGuessAtAnUnreadableCheckout(t *testing.T) {
	if _, err := declaredSchedules(t.TempDir()); err == nil {
		t.Fatal("a checkout with no config read as declaring nothing")
	}
	if _, err := declaredSchedules(filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Fatal("a missing checkout read as declaring nothing")
	}
}

func TestDeclaredSchedulesOnAConfigWithNoCadence(t *testing.T) {
	declared, err := declaredSchedules(writeRepo(t, "svc", `  - name: manual
    entrypoint: Manual
`))
	if err != nil {
		t.Fatalf("declaredSchedules: %v", err)
	}
	if len(declared) != 0 {
		t.Fatalf("declared %d schedules, want none", len(declared))
	}
}

func TestArmCreatesThenRefreshesWithoutClobberingState(t *testing.T) {
	ctx := context.Background()
	now := at(t, "2026-01-01T00:00:30Z")
	h := newHarness(t, now)
	root := writeRepo(t, "svc", everyMinute)

	report, err := h.svc.Arm(ctx, root, ArmOptions{})
	if err != nil {
		t.Fatalf("Arm: %v", err)
	}
	if report.Armed != 1 || report.Refreshed != 0 || report.Withdrawn != 0 {
		t.Fatalf("first arm: %+v", report)
	}
	id := scheduleID(root, "every-minute", "")
	sched, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, id)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if sched.ArmedBy != "tester@test-host" || !sched.Declared || sched.Paused {
		t.Fatalf("armed row: %+v", sched)
	}
	if sched.NextDueAt == nil || !sched.NextDueAt.Equal(at(t, "2026-01-01T00:01:00Z")) {
		t.Fatalf("next due %v", sched.NextDueAt)
	}
	if !sched.CursorAt.Equal(now) {
		t.Fatalf("cursor = %v, want the arming instant", sched.CursorAt)
	}

	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).PauseAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), id, true); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	h.clock.set(at(t, "2026-01-01T02:00:30Z"))
	cursor := at(t, "2026-01-01T01:59:00Z")
	if err := teststore.ForTeam(t, h.store, store.DefaultTeam).ResolveCronDue(ctx, id, cursor, nil, nil); err != nil {
		t.Fatalf("ResolveCronDue: %v", err)
	}

	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"), []byte(`pipelines:
  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "*/5 * * * *"
          where: local
          tz: America/Denver
          overlap: queue
`), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	report, err = h.svc.Arm(ctx, root, ArmOptions{})
	if err != nil {
		t.Fatalf("re-Arm: %v", err)
	}
	if report.Armed != 0 || report.Refreshed != 1 {
		t.Fatalf("re-arm: %+v", report)
	}
	sched, err = teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, id)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if sched.Cron != "*/5 * * * *" || sched.TZ != "America/Denver" || sched.Overlap != store.CronOverlapQueue {
		t.Errorf("declaration not republished: %+v", sched)
	}
	if !sched.Paused {
		t.Error("re-arming cleared the pause")
	}
	if !sched.CursorAt.Equal(cursor) {
		t.Errorf("re-arming moved the cursor to %v", sched.CursorAt)
	}
}

func TestArmWithdrawsASchedulTheRepoStoppedDeclaring(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute+`  - name: nightly
    entrypoint: Nightly
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
`)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"),
		[]byte("pipelines:\n"+everyMinute), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	report, err := h.svc.Arm(ctx, root, ArmOptions{})
	if err != nil {
		t.Fatalf("re-Arm: %v", err)
	}
	if report.Withdrawn != 1 || len(report.Withdrawals) != 1 || report.Withdrawals[0] != "svc/nightly" {
		t.Fatalf("withdrawal: %+v", report)
	}
	sched, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "nightly", ""))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if sched.Declared {
		t.Error("the withdrawn row is still declared")
	}
}

func TestArmWritesNothingWhenTheProofFails(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute)
	proofErr := errors.New("does not compile")
	_, err := h.svc.Arm(ctx, root, ArmOptions{
		Prove: func(context.Context, string, string) (Proof, error) { return Proof{}, proofErr },
	})
	if !errors.Is(err, proofErr) {
		t.Fatalf("Arm error = %v, want the proof's", err)
	}
	rows, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronSchedules(ctx)
	if err != nil {
		t.Fatalf("ListCronSchedules: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("a failed proof armed %d schedule(s)", len(rows))
	}
}

func TestDisarmRemovesEverySchedulOfTheRepo(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute+`  - name: nightly
    entrypoint: Nightly
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
`)
	other := writeRepo(t, "other", everyMinute)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	if _, err := h.svc.Arm(ctx, other, ArmOptions{}); err != nil {
		t.Fatalf("Arm other: %v", err)
	}
	removed, err := teststore.ForTeam(t, h.store, store.DefaultTeam).DeleteAuthorizedSchedules(ctx, scheduleAuthorization(t, h.store), root)
	if err != nil {
		t.Fatalf("Disarm: %v", err)
	}
	if removed != 2 {
		t.Fatalf("Disarm removed %d, want 2", removed)
	}
	rows, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronSchedules(ctx)
	if err != nil {
		t.Fatalf("ListCronSchedules: %v", err)
	}
	if len(rows) != 1 || rows[0].RepoPath != other {
		t.Fatalf("Disarm touched another repo: %+v", rows)
	}
}

func TestRefreshUpdatesWithdrawsAndReportsAMissingCheckout(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	edited := writeRepo(t, "edited", everyMinute)
	dropped := writeRepo(t, "dropped", everyMinute+`  - name: nightly
    entrypoint: Nightly
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
`)
	gone := writeRepo(t, "gone", everyMinute)
	for _, root := range []string{edited, dropped, gone} {
		if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
			t.Fatalf("Arm %s: %v", root, err)
		}
	}

	if err := os.WriteFile(filepath.Join(edited, ".sparkwing", "sparkwing.yaml"), []byte(`pipelines:
  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "0 4 * * *"
          where: local
`), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dropped, ".sparkwing", "sparkwing.yaml"),
		[]byte("pipelines:\n"+everyMinute), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatalf("remove %s: %v", gone, err)
	}

	report, err := h.svc.refresh(ctx)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if report.Repos != 3 {
		t.Errorf("Repos = %d, want 3", report.Repos)
	}
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], gone) {
		t.Errorf("Refresh errors = %v, want one naming %s", report.Errors, gone)
	}
	if report.Withdrawn != 1 {
		t.Errorf("Withdrawn = %d, want only the dropped pipeline", report.Withdrawn)
	}
	changed, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(edited, "every-minute", ""))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if changed.Cron != "0 4 * * *" {
		t.Errorf("edited cron = %q", changed.Cron)
	}
	vanished, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(gone, "every-minute", ""))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if !vanished.Declared {
		t.Error("a checkout that could not be read disarmed itself")
	}
}

func TestRefreshWritesNothingWhenTheDeclarationIsUnchanged(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute)
	armed := armOne(t, h, root)

	h.clock.set(at(t, "2026-01-01T00:01:30Z"))
	report, err := h.svc.refresh(ctx)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if report.Updated != 0 {
		t.Errorf("Updated = %d, want none: nothing in the repo moved", report.Updated)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, armed.ID)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if !stored.UpdatedAt.Equal(armed.UpdatedAt) {
		t.Errorf("updated_at moved to %v on an unchanged repo", stored.UpdatedAt)
	}

	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"), []byte(`pipelines:
  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "0 4 * * *"
          where: local
`), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	report, err = h.svc.refresh(ctx)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if report.Updated != 1 {
		t.Fatalf("Updated = %d, want the edited cadence stored", report.Updated)
	}
	if stored, err = teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, armed.ID); err != nil || stored.Cron != "0 4 * * *" {
		t.Fatalf("edited row = %+v (err %v)", stored, err)
	}
}

func armOne(t *testing.T, h *harness, root string) store.CronSchedule {
	t.Helper()
	ctx := context.Background()
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	sched, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "every-minute", ""))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	return sched
}

func TestTickWithNothingDue(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	armOne(t, h, writeRepo(t, "svc", `  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
`))
	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Evaluated != 1 || report.Fired != 0 || len(report.Decisions) != 0 {
		t.Fatalf("tick: %+v", report)
	}
	if len(h.launcher.launches()) != 0 {
		t.Fatalf("launched %v", h.launcher.launches())
	}
}

func TestTickFiresADueScheduleAndRecordsIt(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", everyMinute))
	h.clock.set(at(t, "2026-01-01T00:01:05Z"))

	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Evaluated != 1 || report.Fired != 1 {
		t.Fatalf("tick: %+v", report)
	}
	if got := h.launcher.launches(); len(got) != 1 || got[0] != "every-minute@2026-01-01T00:01:00Z" {
		t.Fatalf("launched %v", got)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if !stored.CursorAt.Equal(at(t, "2026-01-01T00:01:00Z")) {
		t.Errorf("cursor = %v", stored.CursorAt)
	}
	if stored.LastOutcome != store.CronOutcomeFired || stored.LastRunID != "run-1" {
		t.Errorf("last fire: %+v", stored)
	}
	if stored.NextDueAt == nil || !stored.NextDueAt.Equal(at(t, "2026-01-01T00:02:00Z")) {
		t.Errorf("next due = %v", stored.NextDueAt)
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, sched.ID, 0)
	if err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 1 || fires[0].Outcome != store.CronOutcomeFired || fires[0].RunID != "run-1" {
		t.Fatalf("fires: %+v", fires)
	}
	tick, err := h.store.AsOperator().GetCronTick(ctx)
	if err != nil {
		t.Fatalf("GetCronTick: %v", err)
	}
	if !tick.At.Equal(h.clock.now()) || tick.Host != "test-host" || tick.Error != "" {
		t.Fatalf("tick record: %+v", tick)
	}
}

func TestTickSkipsWhenThePreviousRunIsStillGoing(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", everyMinute))

	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	if _, err := h.svc.Tick(ctx, false); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	h.launcher.mu.Lock()
	h.launcher.active["run-1"] = true
	h.launcher.mu.Unlock()

	h.clock.set(at(t, "2026-01-01T00:02:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if report.Fired != 0 || report.Skipped != 1 {
		t.Fatalf("tick: %+v", report)
	}
	if len(h.launcher.launches()) != 1 {
		t.Fatalf("a skipped instant launched: %v", h.launcher.launches())
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if !stored.CursorAt.Equal(at(t, "2026-01-01T00:02:00Z")) {
		t.Errorf("a skip did not move the cursor: %v", stored.CursorAt)
	}
	if stored.LastOutcome != store.CronOutcomeSkippedOverlap || stored.LastRunID != "run-1" {
		t.Errorf("a skip should keep the last successful launch: %+v", stored)
	}
}

func TestTickAsksActiveWithTheSchedulesCatchUpWindow(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	armOne(t, h, writeRepo(t, "svc", `  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "* * * * *"
          where: local
          catch_up: 15m
`))
	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	if _, err := h.svc.Tick(ctx, false); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	h.clock.set(at(t, "2026-01-01T00:02:05Z"))
	if _, err := h.svc.Tick(ctx, false); err != nil {
		t.Fatalf("second tick: %v", err)
	}
	h.launcher.mu.Lock()
	defer h.launcher.mu.Unlock()
	if len(h.launcher.staleAfter) != 1 || h.launcher.staleAfter[0] != 15*time.Minute {
		t.Fatalf("Active was given %v, want the schedule's 15m catch-up", h.launcher.staleAfter)
	}
}

func TestTickEvaluatesAStoredCatchUpWindowWithinTheBounds(t *testing.T) {
	due := at(t, "2026-02-01T00:00:00Z")
	for _, tc := range []struct {
		name                     string
		stored, want, staleAfter time.Duration
	}{
		{"zero", 0, 2 * time.Minute, time.Hour},
		{"under the floor", time.Minute, 2 * time.Minute, 2 * time.Minute},
		{"within the bounds", 15 * time.Minute, 15 * time.Minute, 15 * time.Minute},
		{"over the ceiling", 48 * time.Hour, 24 * time.Hour, 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tick := func(h *harness, now time.Time) [3]int {
				h.clock.set(now)
				report, err := h.svc.Tick(t.Context(), false)
				if err != nil {
					t.Fatalf("Tick: %v", err)
				}
				return [3]int{report.Fired, report.Missed, report.Failed}
			}
			armed := func() *harness {
				h := newHarness(t, due.Add(-time.Minute))
				sched := armOne(t, h, writeRepo(t, "svc", strings.Replace(everyMinute, "* * * * *", "0 0 1 * *", 1)))
				if err := teststore.ForTeam(t, h.store, store.DefaultTeam).SetCronOverride(t.Context(), sched.ID, store.CronOverride{CatchUp: &tc.stored}); err != nil {
					t.Fatalf("SetCronOverride: %v", err)
				}
				return h
			}
			if got := tick(armed(), due.Add(tc.want+time.Second)); got != [3]int{0, 1, 0} {
				t.Errorf("a second past the window: fired, missed, failed = %v, want one miss", got)
			}
			h := armed()
			if got := tick(h, due.Add(tc.want)); got != [3]int{1, 0, 0} {
				t.Errorf("at the end of the window: fired, missed, failed = %v, want one fire", got)
			}
			tick(h, due.AddDate(0, 1, 0))
			if got := h.launcher.staleAfter; len(got) != 1 || got[0] != tc.staleAfter {
				t.Errorf("Active was given %v, want %v", got, tc.staleAfter)
			}
		})
	}
}

func TestListShowsTheCatchUpWindowTheTickUses(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stored, want time.Duration
		clamped      bool
	}{
		{"zero", 0, 0, false},
		{"under the floor", time.Minute, 2 * time.Minute, true},
		{"within the bounds", 15 * time.Minute, 15 * time.Minute, false},
		{"over the ceiling", 48 * time.Hour, 24 * time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
			sched := armOne(t, h, writeRepo(t, "svc", everyMinute))
			if err := teststore.ForTeam(t, h.store, store.DefaultTeam).SetCronOverride(t.Context(), sched.ID, store.CronOverride{CatchUp: &tc.stored}); err != nil {
				t.Fatalf("SetCronOverride: %v", err)
			}
			rows, err := h.svc.List(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatalf("List = %+v, %v", rows, err)
			}
			if got := rows[0]; got.Effective.CatchUp != tc.want || got.CatchUpClamped != tc.clamped {
				t.Fatalf("effective window = %v, clamped %v; want %v, clamped %v", got.Effective.CatchUp, got.CatchUpClamped, tc.want, tc.clamped)
			}
		})
	}
}

func TestArmRefusesCatchUpAboveCeiling(t *testing.T) {
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", strings.Replace(everyMinute, "where: local", "where: local\n          catch_up: 720h", 1))
	if _, err := h.svc.Arm(t.Context(), root, ArmOptions{}); err == nil || !strings.Contains(err.Error(), "catch_up") {
		t.Fatalf("Arm = %v, want catch_up refusal", err)
	}
	rows, err := h.svc.List(t.Context())
	if err != nil || len(rows) != 0 {
		t.Fatalf("invalid arm persisted schedules: %+v, %v", rows, err)
	}
}

func TestTickQueuesOverAnActiveRunWhenThePolicySaysSo(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	armOne(t, h, writeRepo(t, "svc", `  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "* * * * *"
          where: local
          overlap: queue
`))
	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	if _, err := h.svc.Tick(ctx, false); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	h.launcher.mu.Lock()
	h.launcher.active["run-1"] = true
	h.launcher.mu.Unlock()

	h.clock.set(at(t, "2026-01-01T00:02:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if report.Fired != 1 || report.Skipped != 0 {
		t.Fatalf("queue policy: %+v", report)
	}
	if len(h.launcher.launches()) != 2 {
		t.Fatalf("launches: %v", h.launcher.launches())
	}
}

func TestTickRecordsACatchUpBacklogAsOneMissAndAdvancesTheCursor(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", `  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "* * * * *"
          where: local
          catch_up: 2m
`))
	h.clock.set(at(t, "2026-01-01T01:00:20Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Missed != 1 || report.Fired != 1 {
		t.Fatalf("catch-up: %+v", report)
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, sched.ID, 0)
	if err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 2 {
		t.Fatalf("fires: %+v", fires)
	}
	var missed *store.CronFire
	for i := range fires {
		if fires[i].Outcome == store.CronOutcomeMissed {
			missed = &fires[i]
		}
	}
	if missed == nil {
		t.Fatalf("no missed row: %+v", fires)
	}
	if !strings.Contains(missed.Detail, "due instants missed") {
		t.Errorf("missed detail = %q", missed.Detail)
	}
	if !missed.DueAt.Equal(at(t, "2026-01-01T00:59:00Z")) {
		t.Errorf("the missed row should carry the newest missed instant, got %v", missed.DueAt)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if !stored.CursorAt.Equal(at(t, "2026-01-01T01:00:00Z")) {
		t.Errorf("cursor = %v, want the fired instant", stored.CursorAt)
	}
	if got := h.launcher.launches(); len(got) != 1 || got[0] != "every-minute@2026-01-01T01:00:00Z" {
		t.Fatalf("launched %v", got)
	}
}

func TestTickAdvancesAPausedScheduleWithoutFiring(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", everyMinute))
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).PauseAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), sched.ID, true); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	h.clock.set(at(t, "2026-01-01T00:05:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Evaluated != 0 || report.Fired != 0 {
		t.Fatalf("a paused schedule was evaluated: %+v", report)
	}
	if len(h.launcher.launches()) != 0 {
		t.Fatalf("a paused schedule launched: %v", h.launcher.launches())
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if stored.NextDueAt == nil || !stored.NextDueAt.Equal(at(t, "2026-01-01T00:06:00Z")) {
		t.Fatalf("next due = %v", stored.NextDueAt)
	}
	if !stored.CursorAt.Equal(at(t, "2026-01-01T00:05:00Z")) {
		t.Fatalf("cursor = %v, want the latest instant that came due", stored.CursorAt)
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, sched.ID, 0)
	if err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 0 {
		t.Fatalf("a paused schedule recorded %+v", fires)
	}
}

func TestResumeDoesNotReplayThePauseWindow(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", everyMinute))
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).PauseAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), sched.ID, true); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	// safety: no tick lands during the pause, so only Resume can move the cursor.
	h.clock.set(at(t, "2026-01-08T00:00:30Z"))
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).PauseAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), sched.ID, false); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	h.clock.set(at(t, "2026-01-08T00:01:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Missed != 0 {
		t.Fatalf("resuming replayed the week it was paused: %+v", report)
	}
	if report.Fired != 1 || len(h.launcher.launches()) != 1 {
		t.Fatalf("tick: %+v, launches %v", report, h.launcher.launches())
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, sched.ID, 0)
	if err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 1 || fires[0].Outcome != store.CronOutcomeFired {
		t.Fatalf("fires: %+v", fires)
	}
}

func TestTickNeverFiresAnUndeclaredSchedule(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute)
	sched := armOne(t, h, root)
	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"),
		[]byte("pipelines: []\n"), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Evaluated != 0 || report.Fired != 0 {
		t.Fatalf("an undeclared schedule fired: %+v", report)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if stored.Declared {
		t.Error("the tick's refresh did not withdraw the row")
	}
}

func TestTickRecordsALauncherFailureAndKeepsGoing(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	broken := armOne(t, h, writeRepo(t, "broken", everyMinute))
	healthyRoot := writeRepo(t, "healthy", everyMinute)
	if _, err := h.svc.Arm(ctx, healthyRoot, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	healthy := scheduleID(healthyRoot, "every-minute", "")

	first, second := broken.ID, healthy
	if broken.RepoPath > healthyRoot {
		first, second = healthy, broken.ID
	}
	h.launcher.mu.Lock()
	h.launcher.launchErr = errors.New("consumer will not start")
	h.launcher.mu.Unlock()

	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Failed != 2 {
		t.Fatalf("both launches failed, report: %+v", report)
	}
	for _, id := range []string{first, second} {
		stored, gerr := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, id)
		if gerr != nil {
			t.Fatalf("GetCronSchedule: %v", gerr)
		}
		if stored.LastOutcome != store.CronOutcomeFailed {
			t.Errorf("%s last outcome = %q", id, stored.LastOutcome)
		}
		if !stored.CursorAt.Equal(at(t, "2026-01-01T00:01:00Z")) {
			t.Errorf("%s cursor = %v; a failure must still move it", id, stored.CursorAt)
		}
		fires, ferr := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, id, 0)
		if ferr != nil {
			t.Fatalf("ListCronFires: %v", ferr)
		}
		if len(fires) != 1 || fires[0].Detail != "consumer will not start" {
			t.Errorf("%s fires: %+v", id, fires)
		}
	}
}

func TestASecondTickIsRefusedWhileTheFirstHoldsTheLock(t *testing.T) {
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	unlock, err := lockTick(h.svc.LockPath)
	if err != nil {
		t.Fatalf("lockTick: %v", err)
	}
	defer unlock()
	if _, err := h.svc.Tick(context.Background(), false); !errors.Is(err, errTickRunning) {
		t.Fatalf("Tick error = %v, want ErrTickRunning", err)
	}
}

func TestDryRunEvaluatesAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", everyMinute))
	h.clock.set(at(t, "2026-01-01T00:01:05Z"))

	report, err := h.svc.Tick(ctx, true)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Fired != 1 || len(report.Decisions) != 1 {
		t.Fatalf("dry run did not report the fire: %+v", report)
	}
	if len(h.launcher.launches()) != 0 {
		t.Fatalf("a dry run launched %v", h.launcher.launches())
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, sched.ID)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if !stored.CursorAt.Equal(sched.CursorAt) {
		t.Errorf("a dry run moved the cursor to %v", stored.CursorAt)
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, sched.ID, 0)
	if err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 0 {
		t.Errorf("a dry run recorded %d fire(s)", len(fires))
	}
	tick, err := h.store.AsOperator().GetCronTick(ctx)
	if err != nil {
		t.Fatalf("GetCronTick: %v", err)
	}
	if !tick.At.IsZero() {
		t.Errorf("a dry run recorded a tick at %v", tick.At)
	}
}

func TestResolveByIDDisplayNameAndBarePipeline(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute+`  - name: nightly
    entrypoint: Nightly
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
`)
	sched := armOne(t, h, root)

	for _, name := range []string{sched.ID, "svc/every-minute", "every-minute"} {
		got, err := h.svc.Resolve(ctx, name)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", name, err)
		}
		if got.ID != sched.ID {
			t.Errorf("Resolve(%q) = %s, want %s", name, got.ID, sched.ID)
		}
	}
	if _, err := h.svc.Resolve(ctx, "nope"); err == nil {
		t.Fatal("Resolve of an unknown name succeeded")
	}
}

func TestResolveNamesTheCandidatesWhenABareNameIsAmbiguous(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	for _, name := range []string{"alpha", "beta"} {
		if _, err := h.svc.Arm(ctx, writeRepo(t, name, everyMinute), ArmOptions{}); err != nil {
			t.Fatalf("Arm %s: %v", name, err)
		}
	}
	_, err := h.svc.Resolve(ctx, "every-minute")
	if !errors.Is(err, errAmbiguousName) {
		t.Fatalf("Resolve error = %v, want ErrAmbiguousName", err)
	}
	for _, want := range []string{"alpha/every-minute", "beta/every-minute"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if got, rerr := h.svc.Resolve(ctx, "alpha/every-minute"); rerr != nil || got.Pipeline != "every-minute" {
		t.Fatalf("Resolve of the display name: %v %+v", rerr, got)
	}
}

func TestUpcomingReadsTheScheduleInItsOwnZone(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", `  - name: every-minute
    entrypoint: EveryMinute
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
          tz: America/Denver
`))
	got, err := h.svc.Upcoming(ctx, sched.ID, 2)
	if err != nil {
		t.Fatalf("Upcoming: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Upcoming returned %d instants", len(got))
	}
	// safety: 03:00 in America/Denver is 10:00 UTC in January.
	if !got[0].Equal(at(t, "2026-01-01T10:00:00Z")) {
		t.Errorf("first instant = %v", got[0].UTC())
	}
	if !got[1].Equal(at(t, "2026-01-02T10:00:00Z")) {
		t.Errorf("second instant = %v", got[1].UTC())
	}
}

func TestListAndShowDeriveNameStateAndZone(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "svc", everyMinute))
	rows, err := h.svc.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) != 1 || rows[0].Display != "svc/every-minute" || rows[0].State != stateArmed {
		t.Fatalf("rows: %+v", rows)
	}
	if rows[0].Location != time.UTC {
		t.Errorf("location = %v, want UTC", rows[0].Location)
	}
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).PauseAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), sched.ID, true); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	row, fires, err := h.svc.Show(ctx, sched.ID, 5)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if row.State != statePaused || len(fires) != 0 {
		t.Fatalf("show: %+v %+v", row, fires)
	}
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).PauseAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), sched.ID, false); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if row, _, err = h.svc.Show(ctx, sched.ID, 5); err != nil || row.State != stateArmed {
		t.Fatalf("resume: %v %+v", err, row)
	}
}

func TestTeamScheduleIDKeepsTheOperatorsIDsAndSeparatesTeams(t *testing.T) {
	repo, pipeline := "https://github.com/acme/app.git", "nightly"
	if got, want := teamScheduleID(store.DefaultTeam, repo, pipeline, "default"), scheduleID(repo, pipeline, "default"); got != want {
		t.Errorf("the operator's id = %s, want the unchanged %s", got, want)
	}
	if teamScheduleID("", repo, pipeline, "default") != scheduleID(repo, pipeline, "default") {
		t.Error("an empty team does not name the operator's id")
	}
	a, b := teamScheduleID("team-a", repo, pipeline, "default"), teamScheduleID("team-b", repo, pipeline, "default")
	if a == b || a == scheduleID(repo, pipeline, "default") {
		t.Errorf("two teams arm one schedule under ids %s and %s", a, b)
	}
}

func TestTickRetriesAbortedIntakeWithoutConsumingTheDueInstant(t *testing.T) {
	for _, code := range []string{"40P01", "40001", "55P03"} {
		t.Run(code, func(t *testing.T) {
			h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
			row := armOne(t, h, writeRepo(t, "retry", everyMinute))
			h.launcher.launchErr = fmt.Errorf("launch: %w", &pgconn.PgError{Code: code})
			h.clock.set(at(t, "2026-01-01T00:01:05Z"))
			report, err := h.svc.Tick(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			tenant := teststore.ForTeam(t, h.store, store.DefaultTeam)
			stored, err := tenant.GetCronSchedule(t.Context(), row.ID)
			if err != nil || !stored.CursorAt.Equal(row.CursorAt) || report.Failed != 1 {
				t.Fatalf("aborted intake consumed due instant: %+v %+v %v", stored, report, err)
			}
			fires, err := tenant.ListCronFires(t.Context(), row.ID, 10)
			if err != nil || len(fires) != 0 {
				t.Fatalf("aborted fire recorded: %+v %v", fires, err)
			}
			h.launcher.launchErr = nil
			report, err = h.svc.Tick(t.Context(), false)
			if err != nil || report.Fired != 1 {
				t.Fatalf("retry: %+v %v", report, err)
			}
		})
	}
}

func scheduleAuthorization(t *testing.T, st *store.Store) capability.Authorized {
	t.Helper()
	snapshot, err := st.AsOperator().ReadAuthentication(t.Context(), capability.CredentialLookup{Class: capability.CredentialPeer, Peer: capability.Subject{Kind: capability.SubjectLocal, ID: "test-peer"}}, capability.RequestEvidence{})
	if err != nil {
		t.Fatal(err)
	}
	return capability.Authorized{Principal: snapshot.Authorities[0].Principal, Target: capability.Target{Team: string(store.DefaultTeam)}}
}

func TestTickStoresALookupFailureWithoutTheResolverAddress(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	sched := armOne(t, h, writeRepo(t, "unresolved", everyMinute))
	cause := &sourceurl.HostLookupError{Host: "gitlab.com", Err: &net.DNSError{Err: "server misbehaving", Name: "gitlab.com", Server: "10.255.255.254:53", IsTemporary: true}}
	h.launcher.mu.Lock()
	h.launcher.launchErr = cause
	h.launcher.mu.Unlock()

	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil || report.Failed != 1 || len(report.Decisions) != 1 || !errors.Is(report.Decisions[0].Cause, cause) {
		t.Fatalf("tick report %+v, err=%v; want the failure with its full cause", report, err)
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, sched.ID, 0)
	if err != nil || len(fires) != 1 || fires[0].Detail != `could not resolve repository host "gitlab.com"` {
		t.Fatalf("fires: %+v, err=%v", fires, err)
	}
}

func TestTickDoesNotLaunchBesideARunItCannotLookUp(t *testing.T) {
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	row := armOne(t, h, writeRepo(t, "lookup", everyMinute))
	tick := func(now string) TickReport {
		t.Helper()
		h.clock.set(at(t, now))
		report, err := h.svc.Tick(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	if report := tick("2026-01-01T00:01:05Z"); report.Fired != 1 {
		t.Fatalf("first fire: %+v", report)
	}
	h.launcher.activeErr = errors.New("run lookup unavailable")
	for _, now := range []string{"2026-01-01T00:02:05Z", "2026-01-01T00:02:35Z", "2026-01-01T00:03:05Z"} {
		report := tick(now)
		if report.Fired != 0 || report.Failed != 1 || !strings.Contains(strings.Join(report.Errors, "\n"), "run lookup unavailable") {
			t.Fatalf("tick at %s with an unanswered run lookup = %+v; want a reported failure and no launch", now, report)
		}
	}
	if launches := h.launcher.launches(); len(launches) != 1 {
		t.Fatalf("launched beside a run it could not look up: %v", launches)
	}
	h.launcher.activeErr = nil
	if report := tick("2026-01-01T00:03:35Z"); report.Fired != 1 {
		t.Fatalf("the due instant did not survive the failed lookups: %+v", report)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(t.Context(), row.ID)
	if err != nil || !stored.CursorAt.Equal(at(t, "2026-01-01T00:03:00Z")) {
		t.Fatalf("cursor after recovery = %+v, %v", stored, err)
	}
}

func TestTickDatesALongBacklogAtItsNewestMissedInstant(t *testing.T) {
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	row := armOne(t, h, writeRepo(t, "backlog", everyMinute))
	h.clock.set(at(t, "2026-01-09T00:00:30Z"))
	report, err := h.svc.Tick(t.Context(), false)
	if err != nil || report.Fired != 1 || report.Missed != 1 {
		t.Fatalf("tick after eight idle days = %+v, %v; want one fire and one miss", report, err)
	}
	fires, err := h.svc.Schedules.ListCronFires(t.Context(), row.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var missed []time.Time
	for _, fire := range fires {
		if fire.Outcome == store.CronOutcomeMissed {
			missed = append(missed, fire.DueAt.UTC())
		}
	}
	if want := at(t, "2026-01-08T23:59:00Z"); len(missed) != 1 || !missed[0].Equal(want) {
		t.Fatalf("missed rows are dated %v, want one at the newest missed instant %s", missed, want)
	}
}
