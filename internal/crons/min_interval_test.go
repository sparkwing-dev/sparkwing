package crons

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestRefuseBelowMinInterval(t *testing.T) {
	if err := refuseBelowMinInterval("*/5 * * * *", "UTC", 0); err != nil {
		t.Fatalf("an unset guard refused %v", err)
	}
	if err := refuseBelowMinInterval("", "UTC", 900); err != nil {
		t.Fatalf("an empty expression refused %v", err)
	}
	for _, tz := range []string{"UTC", "local"} {
		t.Run(tz, func(t *testing.T) {
			if err := refuseBelowMinInterval("0 * * * *", tz, 900); err != nil {
				t.Errorf("an hourly schedule refused %v", err)
			}
			err := refuseBelowMinInterval("*/5 * * * *", tz, 900)
			var refused *store.ComputeLimitError
			if !errors.As(err, &refused) || refused.Limit != store.ComputeLimitCronSeconds {
				t.Fatalf("a five-minute schedule under a fifteen-minute guard = %v", err)
			}
			if refused.Observed != 300 || refused.Cap != 900 {
				t.Fatalf("refusal = %+v, want 300 observed against 900", refused)
			}
		})
	}
}

// safety: a guard set after a schedule was armed still binds it, so the tick
// measures the cadence again rather than trusting arming time.
func TestTickRefusesAScheduleBelowTheMinInterval(t *testing.T) {
	svc := pushedService(t)
	svc.Side = store.CronWhereController
	ctx := context.Background()
	next := time.Now().Add(time.Minute)
	if _, _, err := svc.Schedules.ArmCronSchedule(ctx, store.CronSchedule{
		ID: "crn_sweep", RepoPath: pushedRepoURL, Pipeline: "sweep", Name: "default",
		Cron: "*/5 * * * *", TZ: "UTC", Overlap: store.CronOverlapSkip,
		Where: store.CronWhereController, GitBranch: "main", NextDueAt: &next,
		GitHubInstallationID: 7, GitHubRepositoryID: 701,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Operator.WriteComputeLimits(ctx, teststore.OperatorAuthorized(t, svc.Store, ""), map[string]int64{store.ComputeLimitCronSeconds: 900}); err != nil {
		t.Fatalf("set the guard: %v", err)
	}

	report, err := svc.Tick(ctx, true)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Failed != 1 || report.Fired != 0 {
		t.Fatalf("report = %+v, want the schedule refused and nothing fired", report)
	}
	if len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "min_cron_interval_seconds") {
		t.Fatalf("errors = %v, want the guard named", report.Errors)
	}

	if _, err := svc.Operator.WriteComputeLimits(ctx, teststore.OperatorAuthorized(t, svc.Store, ""), map[string]int64{store.ComputeLimitCronSeconds: 0}); err != nil {
		t.Fatalf("clear the guard: %v", err)
	}
	report, err = svc.Tick(ctx, true)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Failed != 0 {
		t.Fatalf("report = %+v, want no refusal once the guard is cleared", report)
	}
}

func TestTickFiresALocalZoneScheduleThatMeetsTheMinInterval(t *testing.T) {
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	h.svc.Side = store.CronWhereController
	if _, _, err := h.svc.Schedules.ArmCronSchedule(t.Context(), store.CronSchedule{
		ID: "crn_sweep", RepoPath: pushedRepoURL, Pipeline: "sweep", Name: "default",
		Cron: "0 * * * *", TZ: "local", Overlap: store.CronOverlapSkip, CatchUp: time.Hour,
		Where: store.CronWhereController, GitBranch: "main",
		GitHubInstallationID: 7, GitHubRepositoryID: 701,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Operator.WriteComputeLimits(t.Context(), teststore.OperatorAuthorized(t, h.store, ""), map[string]int64{store.ComputeLimitCronSeconds: 900}); err != nil {
		t.Fatalf("set the guard: %v", err)
	}
	h.clock.set(at(t, "2026-01-01T01:00:30Z"))

	report, err := h.svc.Tick(t.Context(), true)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if report.Fired != 1 || report.Failed != 0 || len(report.Errors) != 0 {
		t.Fatalf("fired, failed, errors = %d, %d, %v; want one fire", report.Fired, report.Failed, report.Errors)
	}
}

func TestTickDoesNotLaunchWhileTheMinIntervalCannotBeRead(t *testing.T) {
	h := newHarness(t, at(t, "2026-01-01T00:00:30Z"))
	h.svc.Side = store.CronWhereController
	if _, _, err := h.svc.Schedules.ArmCronSchedule(t.Context(), store.CronSchedule{
		ID: "crn_sweep", RepoPath: pushedRepoURL, Pipeline: "sweep", Name: "default",
		Cron: "0 * * * *", TZ: "UTC", Overlap: store.CronOverlapQueue, CatchUp: time.Hour,
		Where: store.CronWhereController, GitBranch: "main",
		GitHubInstallationID: 7, GitHubRepositoryID: 701,
	}); err != nil {
		t.Fatal(err)
	}
	h.clock.set(at(t, "2026-01-01T01:00:30Z"))
	armed, err := h.svc.Schedules.GetCronSchedule(t.Context(), "crn_sweep")
	if err != nil {
		t.Fatal(err)
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := teststore.SQL(t, h.store).ExecContext(t.Context(), "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
			t.Fatal(err)
		}
	}

	rename("settings", "settings_away")
	var report TickReport
	h.svc.tickOne(t.Context(), armed, h.svc.now(), false, &report)
	rename("settings_away", "settings")
	if report.Fired != 0 || report.Failed != 1 || len(report.Errors) != 1 {
		t.Fatalf("tick with an unreadable minimum interval = %+v; want one reported failure and no launch", report)
	}
	if got := h.launcher.launches(); len(got) != 0 {
		t.Fatalf("launched %v without reading the minimum interval", got)
	}

	recovered, err := h.svc.Tick(t.Context(), false)
	if err != nil || recovered.Fired != 1 {
		t.Fatalf("the due instant did not survive the failed read: %+v, %v", recovered, err)
	}
}
