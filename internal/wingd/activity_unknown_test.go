package wingd_test

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
	"github.com/sparkwing-dev/sparkwing/internal/wingd/localcontroller"
)

type allowRunner struct{}

func (allowRunner) CheckRunner(context.Context, string) error { return nil }

func TestControllerWithUnreadableActivityNeverIdleExitsAndStillStops(t *testing.T) {
	// safety: process-wide signal handling must start outside a synctest bubble.
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	signal.Stop(interrupt)
	for _, recovers := range []bool{false, true} {
		name := "stop while unreadable"
		if recovers {
			name = "idle exit after recovery"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				home := t.TempDir()
				var db *sql.DB
				cfg := localcontroller.Config{Bind: func(_ context.Context, b localcontroller.Binding) (localcontroller.Services, error) {
					teststore.RegisterSQLite(t, b.Store, filepath.Join(b.Home, "state.db"))
					db = teststore.SQL(t, b.Store)
					b.Controller.RunnerPolicy = allowRunner{}
					state, err := localcontroller.NewState(b)
					return localcontroller.Services{
						State:  state,
						HTTP:   localhostwire.LocalHTTP{API: http.NotFoundHandler(), Dashboard: http.NotFoundHandler()},
						Runner: func(ctx context.Context, _ wingd.LocalReports) error { <-ctx.Done(); return ctx.Err() },
					}, err
				}}
				runtime, err := wingd.NewUnconnectedRuntime(home, cfg.Open)
				if err != nil {
					t.Fatal(err)
				}
				exited := make(chan error, 1)
				go func() { exited <- runtime.Run(t.Context(), wingd.LocalStartOptions{Home: home, Version: "v1"}) }()
				if _, err := runtime.AwaitReady(t.Context()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(1500 * time.Millisecond)
				var restore string
				if err := db.QueryRowContext(t.Context(), `SELECT sql FROM sqlite_master WHERE name='idx_runs_live'`).Scan(&restore); err != nil {
					t.Fatal(err)
				}
				// safety: the activity query names this index, so every read fails while it is gone.
				if _, err := db.ExecContext(t.Context(), `DROP INDEX idx_runs_live`); err != nil {
					t.Fatal(err)
				}
				time.Sleep(45 * time.Minute)
				synctest.Wait()
				select {
				case err := <-exited:
					t.Fatalf("the controller exited while its activity was unknown: %v", err)
				default:
				}
				if status, err := runtime.Status(t.Context()); err != nil || !status.Running || !status.Activity.Unknown {
					t.Fatalf("status while activity is unknown: %+v: %v", status, err)
				}
				if recovers {
					if _, err := db.ExecContext(t.Context(), restore); err != nil {
						t.Fatal(err)
					}
					time.Sleep(21 * time.Minute)
				} else if err := runtime.Drain(t.Context()); err != nil {
					t.Fatalf("stop while activity is unknown: %v", err)
				}
				synctest.Wait()
				select {
				case err := <-exited:
					if err != nil {
						t.Fatalf("controller exit: %v", err)
					}
				default:
					t.Fatal("the controller is still running")
				}
			})
		})
	}
}
