package localcontroller

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	logs := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

func seedLapsedOwnerAndFinishableRun(t *testing.T, b Binding, suffix string) {
	t.Helper()
	db := stateSQL(t, b)
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER IF NOT EXISTS refuse_stuck BEFORE UPDATE OF status ON runs WHEN NEW.id LIKE '%-stuck' BEGIN SELECT RAISE(ABORT,'stuck run refused'); END`); err != nil {
		t.Fatal(err)
	}
	seedOwner(t, b, "owner-"+suffix, true)
	id := "controller-" + suffix
	if err := teststore.SeedRun(b.Store, t.Context(), b.Tenant.Team(), store.Run{RunSummary: runstate.RunSummary{ID: id, Pipeline: "p", Status: "running", StartedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE runs SET dispatch='controller',sealed_at=1,spec_json=?,spec_hash='spec',plan_json=?,plan_hash='plan',plan_accepted_generation=1 WHERE id=?`, []byte(`{}`), []byte(`{"jobs":[]}`), id); err != nil {
		t.Fatal(err)
	}
}

func wantRunState(t *testing.T, b Binding, id string, want runstate.RunState) {
	t.Helper()
	run, err := b.Tenant.ReadRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if run.State != want {
		t.Errorf("run %s is %s, want %s", id, run.State, want)
	}
}

func TestStartupContinuesPastWorkItCannotRecover(t *testing.T) {
	logs := captureLogs(t)
	var b Binding
	c := openFixture(t, func(_ context.Context, binding Binding) (Services, error) {
		b = binding
		return serviceFixture(b), nil
	})
	seedLapsedOwnerAndFinishableRun(t, b, "a-stuck")
	seedLapsedOwnerAndFinishableRun(t, b, "b-good")
	if _, err := c.Reconcile(t.Context()); err != nil {
		t.Fatalf("one unrecoverable run stopped startup: %v", err)
	}
	wantRunState(t, b, "owner-b-good", runstate.RunFailed)
	wantRunState(t, b, "controller-b-good", runstate.RunSuccess)
	for _, id := range []string{"owner-a-stuck", "controller-a-stuck"} {
		wantRunState(t, b, id, runstate.RunRunning)
		if !strings.Contains(logs.String(), id) {
			t.Errorf("the log does not name %s:\n%s", id, logs)
		}
	}
}

func TestStartupStillFailsWhenItCannotReadStateOrIsCancelled(t *testing.T) {
	captureLogs(t)
	unreadable := errors.New("activity unreadable")
	for _, want := range []error{unreadable, context.Canceled} {
		t.Run(want.Error(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
				services := serviceFixture(b)
				services.State.(*stateFixture).reconcile = func(context.Context) (wingd.LocalActivity, error) {
					if errors.Is(want, unreadable) {
						return wingd.LocalActivity{}, unreadable
					}
					cancel()
					return wingd.LocalActivity{}, nil
				}
				return services, nil
			})
			if _, err := c.Reconcile(ctx); !errors.Is(err, want) {
				t.Fatalf("startup returned %v, want %v", err, want)
			}
			if c.reconciled {
				t.Fatal("failed startup allowed workers to start")
			}
		})
	}
}

func TestMaintenanceContinuesPastFailuresAndLogsThemOnceAMinute(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		var completions, storagePasses atomic.Int32
		var b Binding
		c := openFixture(t, func(_ context.Context, binding Binding) (Services, error) {
			b = binding
			services := serviceFixture(b)
			services.Complete = func(context.Context) error { completions.Add(1); return nil }
			services.Maintain = func(context.Context) { storagePasses.Add(1) }
			return services, nil
		})
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		seedLapsedOwnerAndFinishableRun(t, b, "a-stuck")
		seedLapsedOwnerAndFinishableRun(t, b, "b-good")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- c.Run(ctx, wingd.LocalReports{Activity: func(wingd.LocalActivity) error { return nil }, Runner: func(error) {}})
		}()
		time.Sleep(3500 * time.Millisecond)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("one unrecoverable run stopped the controller: %v", err)
		default:
		}
		wantRunState(t, b, "owner-b-good", runstate.RunFailed)
		wantRunState(t, b, "controller-b-good", runstate.RunSuccess)
		if completions.Load() != 3 || storagePasses.Load() != 1 {
			t.Errorf("after 3 ticks: %d completions and %d storage passes, want 3 and 1", completions.Load(), storagePasses.Load())
		}
		logged := func(want int) {
			t.Helper()
			for _, id := range []string{"owner-a-stuck", "controller-a-stuck"} {
				if got := strings.Count(logs.String(), id); got != want {
					t.Errorf("logged %s %d times, want %d:\n%s", id, got, want, logs)
				}
			}
		}
		logged(1)
		time.Sleep(time.Minute)
		synctest.Wait()
		logged(2)
		if _, err := stateSQL(t, b).ExecContext(t.Context(), `DROP TRIGGER refuse_stuck`); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		wantRunState(t, b, "owner-a-stuck", runstate.RunFailed)
		wantRunState(t, b, "controller-a-stuck", runstate.RunSuccess)
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled controller returned %v", err)
		}
	})
}

func TestFailedActivityReadKeepsTheLastCountsAndRecovers(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		var b Binding
		c := openFixture(t, func(_ context.Context, binding Binding) (Services, error) {
			b = binding
			services := serviceFixture(b)
			var err error
			services.State, err = NewState(b)
			return services, err
		})
		db := stateSQL(t, b)
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
				t.Fatal(err)
			}
		}
		seedOwner(t, b, "live", true)
		exec(`UPDATE triggers SET lease_expires_at=? WHERE id='live'`, int64(math.MaxInt64))
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var reported []wingd.LocalActivity
		done := make(chan error, 1)
		go func() {
			done <- c.Run(ctx, wingd.LocalReports{Activity: func(a wingd.LocalActivity) error { reported = append(reported, a); return nil }, Runner: func(error) {}})
		}()
		wantReports := func(want ...wingd.LocalActivity) {
			t.Helper()
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("a failed activity read stopped the controller: %v", err)
			default:
			}
			if !slices.Equal(reported, want) {
				t.Fatalf("reported %+v, want %+v", reported, want)
			}
		}
		busy := wingd.LocalActivity{Runs: 1, HeldLeases: 1}
		time.Sleep(500 * time.Millisecond)
		wantReports(busy)

		// safety: the activity query names this index, so every read fails while it is gone.
		var restore string
		if err := db.QueryRowContext(t.Context(), `SELECT sql FROM sqlite_master WHERE name='idx_runs_live'`).Scan(&restore); err != nil {
			t.Fatal(err)
		}
		exec(`DROP INDEX idx_runs_live`)
		logged := func(want int) {
			t.Helper()
			if got := strings.Count(logs.String(), `step="activity read"`); got != want {
				t.Fatalf("logged the failed activity read %d times, want %d:\n%s", got, want, logs)
			}
		}
		unknown := busy
		unknown.Unknown = true
		time.Sleep(3 * time.Second)
		wantReports(busy, unknown)
		logged(1)
		time.Sleep(time.Minute)
		wantReports(busy, unknown)
		logged(2)

		exec(restore)
		time.Sleep(time.Second)
		wantReports(busy, unknown, busy)
		seedOwner(t, b, "second", true)
		exec(`UPDATE triggers SET lease_expires_at=? WHERE id='second'`, int64(math.MaxInt64))
		time.Sleep(time.Second)
		wantReports(busy, unknown, busy, wingd.LocalActivity{Runs: 2, HeldLeases: 2})
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled controller returned %v", err)
		}
	})
}
