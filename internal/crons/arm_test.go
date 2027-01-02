package crons

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/pkg/gitenv/testgit"

	"github.com/sparkwing-dev/sparkwing/internal/cronspec"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const twoSidedRepo = `  - name: sweep
    entrypoint: Sweep
    on:
      schedule:
        - name: quick
          cron: "*/15 * * * *"
          where: local
          args:
            depth: shallow
        - name: cluster
          cron: "0 4 * * *"
          where: controller
  - name: nightly
    entrypoint: Nightly
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
`

type fakeCompiler struct {
	mu      sync.Mutex
	asked   []string
	failFor string
}

func newFakeCompiler(t *testing.T) *fakeCompiler {
	t.Helper()
	return &fakeCompiler{}
}

func (c *fakeCompiler) prove(_ context.Context, _, pipeline string) (func() error, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, pipeline)
	if c.failFor == pipeline {
		return nil, fmt.Errorf("pipeline %q does not compile", pipeline)
	}
	return nil, nil
}

func (c *fakeCompiler) proved() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.asked...)
}

func gitRepo(t *testing.T, name, pipelinesBody string) string {
	t.Helper()
	root := writeRepo(t, name, pipelinesBody)
	git(t, root, "init", "--quiet")
	git(t, root, "config", "commit.gpgsign", "false")
	git(t, root, "config", "user.email", "tester@example.invalid")
	git(t, root, "config", "user.name", "tester")
	git(t, root, "add", ".")
	git(t, root, "commit", "--quiet", "-m", "declare the schedules")
	return root
}

func git(t *testing.T, root string, args ...string) string {
	t.Helper()
	out, err := testgit.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestDeclaredSchedulesReadsEveryEntryWithItsNameWhereAndArgs(t *testing.T) {
	root := writeRepo(t, "svc", twoSidedRepo)
	declared, err := declaredSchedules(root)
	if err != nil {
		t.Fatalf("declaredSchedules: %v", err)
	}
	if len(declared) != 3 {
		t.Fatalf("declared %d entries, want 3: %+v", len(declared), declared)
	}
	quick := declared[0]
	if quick.Name != "quick" || quick.selector() != "sweep/quick" || quick.displayName() != "svc/sweep/quick" {
		t.Errorf("first entry: %+v", quick)
	}
	if !quick.local() || quick.Trigger.Args["depth"] != "shallow" {
		t.Errorf("first entry's where and args: %+v", quick.Trigger)
	}
	if declared[1].local() || declared[1].Name != "cluster" {
		t.Errorf("second entry should fire from the controller: %+v", declared[1])
	}
	lone := declared[2]
	if lone.Name != store.CronScheduleDefaultName || lone.displayName() != "svc/nightly" {
		t.Errorf("a lone entry: %+v", lone)
	}
	if lone.ID() != scheduleID(root, "nightly", "") {
		t.Errorf("id = %q", lone.ID())
	}
}

func TestArmPinsTheCheckoutCommitAndSkipsControllerEntries(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", twoSidedRepo)
	compiler := newFakeCompiler(t)

	report, err := h.svc.Arm(ctx, root, ArmOptions{Prove: compiler.prove})
	if err != nil {
		t.Fatalf("Arm: %v", err)
	}
	if report.Armed != 2 || len(report.Schedules) != 2 {
		t.Fatalf("armed: %+v", report)
	}
	if len(report.Controller) != 1 || report.Controller[0] != "svc/sweep/cluster" {
		t.Fatalf("controller entries: %+v", report.Controller)
	}
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "sweep", "cluster")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a controller entry was armed here: %v", err)
	}

	head := git(t, root, "rev-parse", "HEAD")
	quick, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "sweep", "quick"))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if quick.LockedRef != head {
		t.Errorf("locked ref = %q, want HEAD %q", quick.LockedRef, head)
	}
	if quick.Args["depth"] != "shallow" || quick.Where != store.CronWhereLocal {
		t.Errorf("the entry's args and where were not stored: %+v", quick)
	}

	if proved := compiler.proved(); len(proved) != 2 {
		t.Errorf("proved %v, want one compile per pipeline", proved)
	}
}

func TestArmOnlyRestrictsTheEntriesAndRefusesAnUnknownName(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", twoSidedRepo)

	_, err := h.svc.Arm(ctx, root, ArmOptions{Only: []string{"sweep/quick", "nope"}})
	if err == nil {
		t.Fatal("an unknown --only name armed the repo")
	}
	for _, want := range []string{"nope", "sweep/quick", "nightly/default"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	rows, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronSchedules(ctx)
	if err != nil {
		t.Fatalf("ListCronSchedules: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("an unknown name armed %d schedule(s)", len(rows))
	}

	report, err := h.svc.Arm(ctx, root, ArmOptions{Only: []string{"sweep/quick"}})
	if err != nil {
		t.Fatalf("Arm: %v", err)
	}
	if report.Armed != 1 || len(report.Schedules) != 1 {
		t.Fatalf("armed: %+v", report)
	}
	if report.Schedules[0].ID != scheduleID(root, "sweep", "quick") {
		t.Fatalf("armed the wrong entry: %+v", report.Schedules[0])
	}
	if report.Withdrawn != 0 {
		t.Errorf("a subset arm withdrew %d schedule(s) it was not asked about", report.Withdrawn)
	}
}

func TestArmFollowLeavesTheScheduleOnTheCheckout(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	compiler := newFakeCompiler(t)

	if _, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true, Prove: compiler.prove}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	sched, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "every-minute", ""))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if sched.LockedRef != "" {
		t.Fatalf("--follow pinned the schedule: %+v", sched)
	}
	if len(compiler.proved()) != 1 {
		t.Errorf("--follow skipped the proof: %v", compiler.proved())
	}
	rows, err := h.svc.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if rows[0].Lock.State != lockFollows || rows[0].StateDetail != "" {
		t.Errorf("lock: %+v", rows[0].Lock)
	}
}

func TestArmWithoutProofPinsNothing(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	sched, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "every-minute", ""))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if sched.LockedRef != "" {
		t.Fatalf("arming without a compile pinned %q", sched.LockedRef)
	}
}

func TestDisarmRemovesOneScheduleAndItsPin(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", twoSidedRepo)
	compiler := newFakeCompiler(t)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Prove: compiler.prove}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	quick := scheduleID(root, "sweep", "quick")
	scheduleDir := filepath.Join(h.svc.PinRoot, quick)
	if err := os.MkdirAll(scheduleDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := h.svc.Disarm(ctx, quick); err != nil {
		t.Fatalf("Disarm: %v", err)
	}
	if _, err := os.Stat(scheduleDir); !os.IsNotExist(err) {
		t.Errorf("the schedule directory outlived the schedule: %v", err)
	}
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, quick); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the row survived: %v", err)
	}
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "nightly", "")); err != nil {
		t.Errorf("disarming one entry took a sibling with it: %v", err)
	}
}

func TestLockAndUnlockMoveTheScheduleBetweenPinAndCheckout(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	compiler := newFakeCompiler(t)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")

	locked, err := h.svc.Lock(ctx, id, compiler.prove)
	if err != nil {
		t.Fatalf("Lock: %v", err)
	}
	if locked.LockedRef != git(t, root, "rev-parse", "HEAD") {
		t.Fatalf("Lock did not pin: %+v", locked)
	}

	unlocked, err := h.svc.Unlock(ctx, id)
	if err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	if unlocked.LockedRef != "" {
		t.Fatalf("Unlock left a pin: %+v", unlocked)
	}
	if _, err := os.Stat(filepath.Join(h.svc.PinRoot, id)); !os.IsNotExist(err) {
		t.Errorf("Unlock left the schedule directory behind: %v", err)
	}
}

func TestLockRefusesWithoutAReadableCommitAndKeepsThePin(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	compiler := newFakeCompiler(t)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Prove: compiler.prove}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	head := git(t, root, "rev-parse", "HEAD")
	if err := os.Rename(filepath.Join(root, ".git"), filepath.Join(t.TempDir(), "git")); err != nil {
		t.Fatal(err)
	}
	id := scheduleID(root, "every-minute", "")

	_, err := h.svc.Lock(ctx, id, compiler.prove)
	var refusal *apierr.Error
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "no commit can be read") || !strings.Contains(refusal.Message, "not a git repository") {
		t.Errorf("Lock error = %v, want a refusal naming why no commit was read", err)
	}
	sched, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, id)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if sched.LockedRef != head {
		t.Errorf("pin = %q, want the existing %q", sched.LockedRef, head)
	}
}

func TestRefreshDerivesDriftAndLeavesALockedDeclarationAlone(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	compiler := newFakeCompiler(t)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Prove: compiler.prove}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")

	rows, err := h.svc.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if rows[0].Lock.State != lockPinned {
		t.Fatalf("a freshly pinned schedule: %+v", rows[0].Lock)
	}
	if want := "locked " + rows[0].Lock.shortRef(); rows[0].StateDetail != want {
		t.Errorf("state detail = %q, want %q", rows[0].StateDetail, want)
	}

	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"),
		[]byte("pipelines:\n"+strings.Replace(everyMinute, `"* * * * *"`, `"0 4 * * *"`, 1)), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	report, err := h.svc.refresh(ctx)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if report.Updated != 0 || report.Locked != 1 {
		t.Fatalf("refresh read the working tree of a locked schedule: %+v", report)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, id)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if stored.Cron != "* * * * *" {
		t.Errorf("the locked declaration moved to %q", stored.Cron)
	}
	if rows, err = h.svc.List(ctx); err != nil {
		t.Fatalf("List: %v", err)
	}
	if rows[0].Lock.State != lockDirty || rows[0].StateDetail != "locked, checkout dirty" {
		t.Fatalf("an edited working tree: %+v (%q)", rows[0].Lock, rows[0].StateDetail)
	}

	git(t, root, "add", ".")
	git(t, root, "commit", "--quiet", "-m", "move the cadence")
	if rows, err = h.svc.List(ctx); err != nil {
		t.Fatalf("List: %v", err)
	}
	if rows[0].Lock.State != lockAhead || rows[0].StateDetail != "locked, checkout ahead" {
		t.Fatalf("a checkout ahead of the pin: %+v (%q)", rows[0].Lock, rows[0].StateDetail)
	}

	if _, err := h.svc.Arm(ctx, root, ArmOptions{Prove: compiler.prove}); err != nil {
		t.Fatalf("re-Arm: %v", err)
	}
	if rows, err = h.svc.List(ctx); err != nil {
		t.Fatalf("List: %v", err)
	}
	if rows[0].Lock.State != lockPinned || rows[0].Cron != "0 4 * * *" {
		t.Fatalf("re-arming did not re-pin the new commit: %+v", rows[0])
	}
}

func TestRefreshFollowsTheCheckoutForAnUnlockedSchedule(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"),
		[]byte("pipelines:\n"+strings.Replace(everyMinute, `"* * * * *"`, `"0 4 * * *"`, 1)), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	report, err := h.svc.refresh(ctx)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if report.Updated != 1 || report.Locked != 0 {
		t.Fatalf("refresh: %+v", report)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, scheduleID(root, "every-minute", ""))
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if stored.Cron != "0 4 * * *" {
		t.Errorf("an unlocked schedule did not follow the checkout: %q", stored.Cron)
	}
}

func TestSetOverrideRefusesACadenceThatWouldNotEvaluate(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")
	bad := "not a cron"
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).OverrideAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), id, &cronspec.Override{Cron: &bad}); err == nil {
		t.Fatal("an unparseable cron was accepted")
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, id)
	if err != nil {
		t.Fatalf("GetCronSchedule: %v", err)
	}
	if stored.Override != nil {
		t.Fatalf("a refused override was stored: %+v", stored.Override)
	}
}

func TestTickFiresTheEffectiveCadenceAndRecordsItsArgs(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", `  - name: sweep
    entrypoint: Sweep
    on:
      schedule:
        - cron: "0 3 * * *"
          where: local
          args:
            depth: shallow
`)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "sweep", "")
	cron := "* * * * *"
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).OverrideAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), id, &cronspec.Override{
		Cron: &cron,
		Args: &map[string]string{"depth": "deep", "dry-run": "true"},
	}); err != nil {
		t.Fatalf("SetOverride: %v", err)
	}

	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Fired != 1 {
		t.Fatalf("the overridden cadence did not fire: %+v", report)
	}
	if got := h.launcher.launches(); len(got) != 1 || got[0] != "sweep@2026-01-01T00:01:00Z" {
		t.Fatalf("launched %v", got)
	}
	if report.Decisions[0].Args["depth"] != "deep" {
		t.Errorf("the decision carries %v", report.Decisions[0].Args)
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, id, 0)
	if err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 1 || fires[0].Args["depth"] != "deep" || fires[0].Args["dry-run"] != "true" {
		t.Fatalf("the fire did not record what it launched with: %+v", fires)
	}
}

func TestTickRecordsAnOverrideThatStoppedEvaluating(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", everyMinute)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")
	// safety: the store takes any zone string, so an override naming a zone
	// this host cannot load is what a tick has to survive.
	if err := teststore.ForTeam(t, h.store, store.DefaultTeam).SetCronOverride(ctx, id, store.CronOverride{TZ: "Mars/Olympus"}); err != nil {
		t.Fatalf("SetCronOverride: %v", err)
	}

	h.clock.set(at(t, "2026-01-01T00:01:05Z"))
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Failed != 1 || len(h.launcher.launches()) != 0 {
		t.Fatalf("tick: %+v, launches %v", report, h.launcher.launches())
	}
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "Mars/Olympus") {
		t.Fatalf("errors = %v", report.Errors)
	}
	if !strings.Contains(report.Errors[0], "--reset") {
		t.Errorf("the reason does not say how to drop the override: %q", report.Errors[0])
	}
	fires, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, id, 0)
	if err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 1 || fires[0].Outcome != store.CronOutcomeFailed {
		t.Fatalf("fires: %+v", fires)
	}

	h.clock.set(at(t, "2026-01-01T00:02:05Z"))
	if _, err := h.svc.Tick(ctx, false); err != nil {
		t.Fatalf("second Tick: %v", err)
	}
	if fires, err = teststore.ForTeam(t, h.store, store.DefaultTeam).ListCronFires(ctx, id, 0); err != nil {
		t.Fatalf("ListCronFires: %v", err)
	}
	if len(fires) != 1 {
		t.Fatalf("a repeating failure recorded %d fires", len(fires))
	}
}

func TestResolveTakesAnEntrySelectorAndNamesAmbiguousCandidates(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := writeRepo(t, "svc", twoSidedRepo)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	quick := scheduleID(root, "sweep", "quick")
	for _, name := range []string{quick, "svc/sweep/quick", "sweep/quick", "sweep"} {
		got, err := h.svc.Resolve(ctx, name)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", name, err)
		}
		if got.ID != quick {
			t.Errorf("Resolve(%q) = %s, want %s", name, got.ID, quick)
		}
	}

	other := writeRepo(t, "other", twoSidedRepo)
	if _, err := h.svc.Arm(ctx, other, ArmOptions{}); err != nil {
		t.Fatalf("Arm other: %v", err)
	}
	_, err := h.svc.Resolve(ctx, "sweep/quick")
	if !errors.Is(err, errAmbiguousName) {
		t.Fatalf("Resolve error = %v, want ErrAmbiguousName", err)
	}
	for _, want := range []string{"other/sweep/quick", "svc/sweep/quick"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestHealthCountsLocksFollowersAndStaleOverrides(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	pinned := gitRepo(t, "pinned", everyMinute)
	following := writeRepo(t, "following", everyMinute)
	compiler := newFakeCompiler(t)
	if _, err := h.svc.Arm(ctx, pinned, ArmOptions{Prove: compiler.prove}); err != nil {
		t.Fatalf("Arm pinned: %v", err)
	}
	if _, err := h.svc.Arm(ctx, following, ArmOptions{Follow: true}); err != nil {
		t.Fatalf("Arm following: %v", err)
	}
	git(t, pinned, "commit", "--quiet", "--allow-empty", "-m", "move past the pin")

	cron := "*/5 * * * *"
	id := scheduleID(following, "every-minute", "")
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).OverrideAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), id, &cronspec.Override{Cron: &cron}); err != nil {
		t.Fatalf("SetOverride: %v", err)
	}
	if err := os.WriteFile(filepath.Join(following, ".sparkwing", "sparkwing.yaml"),
		[]byte("pipelines:\n"+strings.Replace(everyMinute, `"* * * * *"`, `"0 6 * * *"`, 1)), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	if _, err := h.svc.refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	rows, err := h.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ID == id && (!row.OverrideStale || row.Effective.Cron != cron || strings.Join(row.OverrideFields, ",") != "cron") {
			t.Fatalf("stale override view: %+v", row)
		}
	}

	health, err := h.svc.ControllerHealth(ctx, false)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.Locked != 1 || health.Following != 1 || health.Ahead != 1 || health.StaleOverride != 1 {
		t.Fatalf("counts: %+v", health)
	}
	if !strings.Contains(health.Remedy, "schedules install") {
		t.Errorf("remedy = %q", health.Remedy)
	}
}

func TestArmFollowDropsAnExistingPin(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	compiler := newFakeCompiler(t)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Prove: compiler.prove}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")
	scheduleDir := filepath.Join(h.svc.PinRoot, id)
	if err := os.MkdirAll(scheduleDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true, Prove: compiler.prove}); err != nil {
		t.Fatalf("re-Arm with --follow: %v", err)
	}
	stored, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.LockedRef != "" {
		t.Errorf("--follow left the row pinned to %q", stored.LockedRef)
	}
	if _, err := os.Stat(scheduleDir); !os.IsNotExist(err) {
		t.Errorf("--follow left the schedule directory behind: %v", err)
	}
}

func TestArmWithoutProofRemovesTheScheduleDirectory(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	compiler := newFakeCompiler(t)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Prove: compiler.prove}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")
	if err := os.MkdirAll(filepath.Join(h.svc.PinRoot, id), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Arm(ctx, root, ArmOptions{}); err != nil {
		t.Fatalf("re-Arm without proof: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.svc.PinRoot, id)); !os.IsNotExist(err) {
		t.Errorf("--no-prove left the schedule directory behind: %v", err)
	}
}

func TestArmReportsTheOverridesItReBased(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")
	cron := "*/5 * * * *"
	if _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).OverrideAuthorizedSchedule(ctx, scheduleAuthorization(t, h.store), id, &cronspec.Override{Cron: &cron}); err != nil {
		t.Fatalf("SetOverride: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".sparkwing", "sparkwing.yaml"),
		[]byte("pipelines:\n"+strings.Replace(everyMinute, `"* * * * *"`, `"0 4 * * *"`, 1)), 0o644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	git(t, root, "add", ".")
	git(t, root, "commit", "--quiet", "-m", "move the cadence")

	report, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true})
	if err != nil {
		t.Fatalf("re-Arm: %v", err)
	}
	if len(report.Rebased) != 1 {
		t.Fatalf("report.Rebased = %+v, want the one override the arm moved", report.Rebased)
	}
	rb := report.Rebased[0]
	if rb.Schedule != id || rb.Name != "svc/every-minute" {
		t.Errorf("rebase names %q/%q, want the schedule it moved", rb.Schedule, rb.Name)
	}
	if rb.From.Cron != "* * * * *" || rb.To.Cron != "0 4 * * *" {
		t.Errorf("rebase = %+v, want the old and new declarations", rb)
	}

	again, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true})
	if err != nil {
		t.Fatalf("third Arm: %v", err)
	}
	if len(again.Rebased) != 0 {
		t.Errorf("a settled override was reported re-based again: %+v", again.Rebased)
	}
}

func TestPushedRepoAcceptsEveryCloneURLFormAndNoLocalPath(t *testing.T) {
	for _, url := range []string{
		"https://github.com/acme/widgets.git",
		"ssh://git@github.com/acme/widgets.git",
		"git@github.com:acme/widgets.git",
		"deploy@git.example.com:acme/widgets.git",
		"ci-bot@git.internal.example:srv/widgets",
	} {
		if !pushedRepo(url) {
			t.Errorf("PushedRepo(%q) = false, want true", url)
		}
	}
	for _, path := range []string{
		"/home/avery/code/widgets", "./widgets", "widgets",
		"/tmp/a@b", "git@github.com", "-flag@host:path",
	} {
		if pushedRepo(path) {
			t.Errorf("PushedRepo(%q) = true, want false", path)
		}
	}
}

func TestTickLeavesTheOtherSidesSchedulesAlone(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	root := gitRepo(t, "svc", everyMinute)
	if _, err := h.svc.Arm(ctx, root, ArmOptions{Follow: true}); err != nil {
		t.Fatalf("Arm: %v", err)
	}
	id := scheduleID(root, "every-minute", "")

	if _, _, err := teststore.ForTeam(t, h.store, store.DefaultTeam).ArmCronSchedule(ctx, store.CronSchedule{
		GitHubInstallationID: 7, GitHubRepositoryID: 701,
		ID: "crn_pushed", RepoPath: "https://github.com/acme/widgets.git", Pipeline: "nightly",
		Name: store.CronScheduleDefaultName, Cron: "* * * * *", TZ: "UTC",
		Overlap: store.CronOverlapSkip, CatchUp: time.Hour, Where: store.CronWhereController,
	}); err != nil {
		t.Fatalf("seed a controller row: %v", err)
	}

	h.clock.at = at(t, "2026-01-01T00:02:30Z")
	report, err := h.svc.Tick(ctx, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Evaluated != 1 {
		t.Errorf("the local tick evaluated %d schedules, want only its own", report.Evaluated)
	}
	for _, d := range report.Decisions {
		if d.Schedule.ID != id {
			t.Errorf("the local tick resolved %s, which fires from the controller", d.Schedule.ID)
		}
	}
	pushed, err := teststore.ForTeam(t, h.store, store.DefaultTeam).GetCronSchedule(ctx, "crn_pushed")
	if err != nil {
		t.Fatal(err)
	}
	if !pushed.CursorAt.IsZero() && pushed.LastOutcome != "" {
		t.Errorf("the local tick moved a controller row: %+v", pushed)
	}
}

func TestInstallKeepsThePinWhenNoCommitCanBeRead(t *testing.T) {
	h := newHarness(t, at(t, "2026-01-01T00:00:00Z"))
	root := gitRepo(t, "unreadable", twoSidedRepo)
	opts := ArmOptions{Prove: newFakeCompiler(t).prove}
	first, err := h.svc.Arm(t.Context(), root, opts)
	if err != nil {
		t.Fatal(err)
	}
	git(t, root, "update-ref", "-d", "HEAD")

	_, err = h.svc.Arm(t.Context(), root, opts)
	var refused *apierr.Error
	if !errors.As(err, &refused) || refused.Code != apierr.Conflict || !strings.Contains(refused.Message, "ambiguous argument 'HEAD'") {
		t.Errorf("install with no readable commit = %v, want a refusal naming git's cause", err)
	}
	for _, armed := range first.Schedules {
		stored, err := h.svc.Schedules.GetCronSchedule(t.Context(), armed.ID)
		if err != nil {
			t.Fatal(err)
		}
		if armed.LockedRef == "" || stored.LockedRef != armed.LockedRef {
			t.Errorf("%s pin = %q, want %q", DisplayName(stored), stored.LockedRef, armed.LockedRef)
		}
	}
}
