package localcontroller

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/controller"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/localsecrets"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/secrets"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

type stateFixture struct {
	reconcile func(context.Context) (wingd.LocalActivity, error)
	watch     func(context.Context, func(wingd.LocalActivity) error) error
}

func (*stateFixture) Ready() error { return nil }

func (s *stateFixture) Reconcile(ctx context.Context) (wingd.LocalActivity, error) {
	if s.reconcile != nil {
		return s.reconcile(ctx)
	}
	return wingd.LocalActivity{}, nil
}

func (s *stateFixture) Watch(ctx context.Context, report func(wingd.LocalActivity) error) error {
	if s.watch != nil {
		return s.watch(ctx, report)
	}
	<-ctx.Done()
	return nil
}

type runnerPolicy func(context.Context, string) error

func (p runnerPolicy) CheckRunner(ctx context.Context, version string) error { return p(ctx, version) }

func serviceFixture(b Binding) Services {
	b.Controller.RunnerPolicy = runnerPolicy(func(context.Context, string) error { return nil })
	return Services{
		State:  &stateFixture{},
		HTTP:   localhostwire.LocalHTTP{API: http.NotFoundHandler(), Dashboard: http.NotFoundHandler()},
		Runner: func(ctx context.Context, _ wingd.LocalReports) error { <-ctx.Done(); return ctx.Err() },
	}
}

func openFixture(t *testing.T, bind func(context.Context, Binding) (Services, error)) *localController {
	t.Helper()
	owner, err := (Config{Bind: bind}).Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := owner.(*localController)
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}

// stateSQL reaches the state database that Open created under the binding's home.
func stateSQL(t testing.TB, b Binding) *sql.DB {
	t.Helper()
	teststore.RegisterSQLite(t, b.Store, filepath.Join(b.Home, "state.db"))
	return teststore.SQL(t, b.Store)
}

func seedOwner(t *testing.T, binding Binding, id string, started bool) {
	t.Helper()
	seedOwnerContext(t, t.Context(), binding, id, started)
}

func seedOwnerContext(t *testing.T, ctx context.Context, binding Binding, id string, started bool) {
	t.Helper()
	var start *time.Time
	if started {
		at := time.Unix(0, 1)
		start = &at
	}
	_, err := stateSQL(t, binding).ExecContext(ctx, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,log_retention_class,log_retention_days)
VALUES (?,?,(SELECT COALESCE(MAX(number),0)+1 FROM runs),'pipeline','running',?,'request',1,'gh:1','host','execute','account',1,'r30',30)`, binding.Tenant.Team(), id, []byte(`{"version":1,"request":{"origin":"local"},"provenance":{"trust":"asserted","pipeline":"pipeline","writer":"account/fixture"}}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = stateSQL(t, binding).ExecContext(ctx, `INSERT INTO triggers(team,id,unit_kind,available_at,created_at,needs_labels,prefers_labels)
VALUES (?,?,'trigger',1,1,?,?)`, binding.Tenant.Team(), id, []byte(`[]`), []byte(`[]`))
	if err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedTriggerClaim(binding.Store, ctx, binding.Tenant.Team(), id, runstate.Actor{CapabilityPrefix: "owner-cap", NodeFence: runspec.NodeFence{RunID: runspec.RunID(id), Holder: "owner", Generation: 7}}, time.Unix(0, 1), start); err != nil {
		t.Fatal(err)
	}
}

func TestStorageMaintenanceStartsWithFreshControllerReservation(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1700000000, 0)
	s, err := teststore.OpenExisting(t, filepath.Join(t.TempDir(), "state.db"), teststore.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	const run = "waiting"
	team := store.DefaultTeam
	if err := teststore.SeedRun(s, ctx, team, store.Run{RunSummary: runstate.RunSummary{ID: run, Pipeline: "wait", Status: "running", StartedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if _, err := teststore.Exec(ctx, s, "UPDATE runs SET dispatch='controller',plan_accepted_generation=1,sealed_at=?,spec_json=?,spec_hash='fixture',plan_json=?,plan_hash='fixture' WHERE team=? AND id=?",
		now.UnixNano(), []byte(`{"resolved":{"guards":{"passed":true}}}`), []byte(`{"jobs":[{"id":"job"}]}`), team, run); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedNode(s, ctx, store.Node{RunID: run, NodeID: "job", Status: "pending", SpecHash: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := teststore.SeedNodeReady(s, ctx, run, "job"); err != nil {
		t.Fatal(err)
	}
	db := teststore.SQL(t, s)
	left := func(ctx context.Context) time.Duration {
		t.Helper()
		var expires int64
		if err := db.QueryRowContext(ctx, "SELECT lease_expires_at FROM admission_work WHERE team=? AND run_id=? AND node_id=''", team, run).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		return time.Unix(0, expires).Sub(now)
	}
	called := false
	c := &localController{store: s, operator: s.AsOperator(), services: Services{Maintain: func(ctx context.Context) {
		called = true
		if remaining := left(ctx); remaining != time.Minute {
			t.Fatalf("storage maintenance started with %v left, want a fresh minute", remaining)
		}
		now = now.Add(45 * time.Second)
		if remaining := left(ctx); remaining != 15*time.Second {
			t.Fatalf("storage pass left %v on the reservation", remaining)
		}
	}}}
	for range 2 {
		if err := c.ownRuns(ctx); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(29 * time.Second)
	if err := c.ownRuns(ctx); err != nil {
		t.Fatal(err)
	}
	if remaining := left(ctx); remaining != 31*time.Second {
		t.Fatalf("quiet tick left %v, want 31 seconds", remaining)
	}
	done, err := c.startStorageMaintenance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if !called {
		t.Fatal("storage maintenance did not run")
	}
}

func TestCompositionUsesOneStoreAndRecoversBeforeReadiness(t *testing.T) {
	var binding Binding
	c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
		binding = b
		if b.Tenant.Team() != store.DefaultTeam || b.Controller.ResolveTenant == nil {
			t.Fatal("shared controller did not receive the owned default-team handle")
		}
		seedOwner(t, b, "unstarted", false)
		seedOwner(t, b, "started", true)
		services := serviceFixture(b)
		services.State.(*stateFixture).reconcile = func(ctx context.Context) (wingd.LocalActivity, error) {
			started, err := b.Tenant.ReadRun(ctx, "started")
			if err != nil || started.State != runstate.RunFailed || started.FinishedAt == nil {
				return wingd.LocalActivity{}, fmt.Errorf("started orphan was not recovered: %+v: %w", started, err)
			}
			var status string
			if err := stateSQL(t, b).QueryRowContext(ctx, `SELECT status FROM triggers WHERE team=? AND id='unstarted'`, b.Tenant.Team()).Scan(&status); err != nil {
				return wingd.LocalActivity{}, err
			}
			if status != "pending" {
				return wingd.LocalActivity{}, fmt.Errorf("unstarted owner status: %s", status)
			}
			return wingd.LocalActivity{QueuedTriggers: 1}, nil
		}
		services.Close = func() error { return b.Store.AsOperator().Ping(t.Context()) }
		return services, nil
	})
	activity, err := c.Reconcile(t.Context())
	if err != nil || activity.QueuedTriggers != 1 {
		t.Fatalf("reconciliation: %+v: %v", activity, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := binding.Store.AsOperator().Ping(t.Context()); err == nil {
		t.Fatal("owned store remained open")
	}
	reopened, err := teststore.OpenExisting(t, filepath.Join(binding.Home, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	tenant, err := reopened.ForTeam(t.Context(), store.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	row, err := tenant.ReadRun(t.Context(), "started")
	if err != nil || row.State != runstate.RunFailed {
		t.Fatalf("reopened orphan: %+v: %v", row, err)
	}
}

func TestCompositionCompletesRunsAfterReadinessAndJoinsOnFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("completion unavailable")
		var ready atomic.Bool
		c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
			services := serviceFixture(b)
			services.Complete = func(ctx context.Context) error {
				if !ready.Load() {
					t.Error("completion ran before readiness")
				}
				if err := b.Store.AsOperator().Ping(ctx); err != nil {
					t.Error(err)
				}
				return failure
			}
			return services, nil
		})
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := c.Ready(); err != nil {
			t.Fatal(err)
		}
		ready.Store(true)
		if err := c.Run(t.Context(), wingd.LocalReports{Activity: func(wingd.LocalActivity) error { return nil }, Runner: func(error) {}}); !errors.Is(err, failure) {
			t.Fatalf("completion failure=%v", err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCompositionMaintainsStorageAfterReadinessWhileOwningStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		maintained := make(chan time.Time, 1)
		var ready atomic.Bool
		c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
			services := serviceFixture(b)
			services.Maintain = func(ctx context.Context) {
				if !ready.Load() {
					t.Error("storage scan ran before readiness")
				}
				if err := b.Store.AsOperator().Ping(ctx); err != nil {
					t.Error("storage maintenance lost the elected store:", err)
				}
				select {
				case maintained <- time.Now():
				case <-ctx.Done():
				}
			}
			return services, nil
		})
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := c.Ready(); err != nil {
			t.Fatal(err)
		}
		c.storageInterval = 3 * time.Second
		ready.Store(true)
		ctx, cancel := context.WithCancel(t.Context())
		joined := make(chan error, 1)
		go func() {
			joined <- c.Run(ctx, wingd.LocalReports{Activity: func(wingd.LocalActivity) error { return nil }, Runner: func(error) {}})
		}()
		t.Cleanup(func() {
			cancel()
			if err := <-joined; err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
		first, second := <-maintained, <-maintained
		if second.Sub(first) != c.storageInterval {
			t.Errorf("storage scan interval %s, expected %s", second.Sub(first), c.storageInterval)
		}
		if err := c.Close(); err == nil {
			t.Error("elected store closed while maintenance worker was running")
		}
	})
}

func TestCompositionCleansPartialBindings(t *testing.T) {
	for _, mode := range []string{"bind_error", "cancelled", "incomplete", "runner", "policy", "tenant"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failure, closeFailure := errors.New("bind failed"), errors.New("services close failed")
			var owned *store.Store
			var closed int
			_, err := (Config{Bind: func(_ context.Context, b Binding) (Services, error) {
				owned = b.Store
				services := serviceFixture(b)
				services.Close = func() error {
					closed++
					return errors.Join(closeFailure, b.Store.AsOperator().Ping(t.Context()))
				}
				switch mode {
				case "bind_error":
					return services, failure
				case "cancelled":
					cancel()
				case "incomplete":
					services.HTTP.API = nil
				case "runner":
					services.Runner = nil
				case "policy":
					b.Controller.RunnerPolicy = nil
				case "tenant":
					b.Controller.ResolveTenant = nil
				}
				return services, nil
			}}).Open(ctx, t.TempDir())
			if err == nil || !errors.Is(err, closeFailure) || closed != 1 || owned.AsOperator().Ping(t.Context()) == nil {
				t.Fatalf("partial binding leaked or lost cleanup: close=%d: %v", closed, err)
			}
			if mode == "bind_error" && !errors.Is(err, failure) || mode == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("lost startup failure: %v", err)
			}
		})
	}
}

func TestCompositionJoinsQueueAndActivityBeforeStoreClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("activity failed")
		started, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var closeCount atomic.Int32
		c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
			services := serviceFixture(b)
			services.Runner = func(ctx context.Context, _ wingd.LocalReports) error {
				close(started)
				<-ctx.Done()
				<-release
				defer close(joined)
				return errors.Join(ctx.Err(), b.Store.AsOperator().Ping(context.WithoutCancel(ctx)))
			}
			services.State.(*stateFixture).watch = func(ctx context.Context, report func(wingd.LocalActivity) error) error {
				<-started
				if err := report(wingd.LocalActivity{Runs: 1}); err != nil {
					return err
				}
				return failure
			}
			services.Close = func() error { closeCount.Add(1); return nil }
			return services, nil
		})
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		var reported wingd.LocalActivity
		go func() {
			result <- c.Run(t.Context(), wingd.LocalReports{Activity: func(a wingd.LocalActivity) error { reported = a; return nil }, Runner: func(error) {}})
		}()
		synctest.Wait()
		if err := c.Close(); err == nil || closeCount.Load() != 0 {
			t.Fatal("store close ran before the queue joined")
		}
		close(release)
		if err := <-result; !errors.Is(err, failure) {
			t.Fatalf("lost activity failure: %v", err)
		}
		<-joined
		if reported.Runs != 1 {
			t.Fatal("activity did not reach the runtime")
		}
		for range 2 {
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if closeCount.Load() != 1 {
			t.Fatal("shared services closed more than once")
		}
	})
}

func TestLocalStartupSealingRunsAndJoinsWithoutEndingController(t *testing.T) {
	for _, waitForCancellation := range []bool{false, true} {
		t.Run(fmt.Sprintf("wait_for_cancellation=%t", waitForCancellation), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered := make(chan struct{})
				returned := make(chan struct{})
				c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
					services := serviceFixture(b)
					services.SealPlaintext = func(ctx context.Context) {
						close(entered)
						if waitForCancellation {
							<-ctx.Done()
						}
						close(returned)
					}
					return services, nil
				})
				if _, err := c.Reconcile(t.Context()); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() {
					done <- c.Run(ctx, wingd.LocalReports{Activity: func(wingd.LocalActivity) error { return nil }, Runner: func(error) {}})
				}()
				defer func() { cancel(); <-done }()
				synctest.Wait()
				select {
				case <-entered:
				default:
					t.Fatal("local lifecycle did not start sealing")
				}
				select {
				case err := <-done:
					t.Fatalf("sealing stopped controller: %v", err)
				default:
				}
				cancel()
				synctest.Wait()
				select {
				case <-returned:
				default:
					t.Fatal("controller failed to join startup sealing")
				}
			})
		})
	}
}

func TestLocalStartupSealingMissingKeyStops(t *testing.T) {
	t.Setenv("SPARKWING_SECRETS_KEY", "")
	t.Setenv("SPARKWING_SECRETS_KEY_FILE", filepath.Join(t.TempDir(), "missing.key"))
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		returned := make(chan struct{})
		var b Binding
		c := openFixture(t, func(ctx context.Context, binding Binding) (Services, error) {
			b = binding
			services := serviceFixture(b)
			ring, err := localsecrets.LoadKeyring(localsecrets.KeyringOptions{Home: b.Home})
			if err != nil {
				return Services{}, err
			}
			server := controller.New(b.Store, slog.New(slog.NewJSONHandler(&logs, nil))).WithSecretsCipher(ring.For(b.Store.AsOperator()))
			services.SealPlaintext = func(ctx context.Context) { defer close(returned); server.RunStartupSealing(ctx) }
			return services, nil
		})
		db := stateSQL(t, b)
		foreign, err := secrets.NewCipher(bytes.Repeat([]byte{7}, secrets.KeySize))
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := foreign.SealBound(secrets.PurposeRunArguments, "default", "startup", "schedule:args", false, true, `{"strings":["canary"]}`)
		if err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"argument_document_version":1,"body":"","sealed_arguments":%q}`, envelope)
		if _, err := db.ExecContext(t.Context(), `INSERT INTO cron_schedules(team,id,repo_path,repo_key,pipeline,cron,tz,overlap,catch_up_ns,armed_at,updated_at,cursor_at,args) VALUES ('default','startup','/repo','git:example.com/project','nightly','0 * * * *','UTC','skip',0,1,1,1,?)`, raw); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- c.Run(ctx, wingd.LocalReports{Activity: func(wingd.LocalActivity) error { return nil }, Runner: func(error) {}})
		}()
		defer func() { cancel(); <-done }()
		synctest.Wait()
		select {
		case <-returned:
		default:
			t.Fatal("missing-key local worker kept retrying")
		}
		if err := c.Ready(); err != nil {
			t.Fatal(err)
		}
		if bytes.Count(logs.Bytes(), []byte(`"source":"startup"`)) != 1 || !bytes.Contains(logs.Bytes(), []byte(`"outcome":"skipped"`)) || !bytes.Contains(logs.Bytes(), []byte(`"reason":"no_key"`)) {
			t.Fatalf("summary: %s", logs.String())
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE kind='secrets.startup_sealed' AND attrs LIKE '%"outcome":"skipped"%'`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("audit count=%d err=%v", count, err)
		}
	})
}

func TestBlockedStorageMaintenanceKeepsReapingAndJoins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ticks, passes atomic.Int32
		started := make(chan struct{})
		cancelled := make(chan struct{})
		releaseFirst := make(chan struct{})
		releaseSecond := make(chan struct{})
		c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
			services := serviceFixture(b)
			services.Complete = func(context.Context) error {
				ticks.Add(1)
				return nil
			}
			services.Maintain = func(ctx context.Context) {
				switch passes.Add(1) {
				case 1:
					close(started)
					select {
					case <-releaseFirst:
					case <-ctx.Done():
					}
				case 2:
					<-ctx.Done()
					close(cancelled)
					<-releaseSecond
				}
			}
			return services, nil
		})
		c.storageInterval = 3 * time.Second
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.maintain(ctx) }()
		defer func() {
			cancel()
			close(releaseSecond)
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		}()
		<-started
		<-time.After(c.storageInterval + time.Second)
		synctest.Wait()
		if ticks.Load() < 3 || passes.Load() != 1 {
			t.Errorf("while storage blocked: %d reaper ticks, %d storage passes", ticks.Load(), passes.Load())
		}
		close(releaseFirst)
		synctest.Wait()
		<-time.After(c.storageInterval - time.Nanosecond)
		synctest.Wait()
		if got := passes.Load(); got != 1 {
			t.Errorf("storage started early: %d passes", got)
		}
		<-time.After(time.Nanosecond)
		synctest.Wait()
		if got := passes.Load(); got != 2 {
			t.Fatalf("one interval after completion: %d passes, want 2", got)
		}
		cancel()
		<-cancelled
		synctest.Wait()
		select {
		case err := <-done:
			done <- err
			t.Errorf("maintenance exited before storage joined: %v", err)
		default:
		}
	})
}

func TestRunEffectDeadlineDuringStorageMaintenance(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprintf("active=%t", active), func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			synctest.Test(t, func(t *testing.T) {
				var attempts atomic.Int32
				c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
					services := serviceFixture(b)
					services.Complete = func(context.Context) error {
						if attempts.Add(1) == 2 {
							return fmt.Errorf("reconcile effects: %w", context.DeadlineExceeded)
						}
						return nil
					}
					if active {
						services.Maintain = func(ctx context.Context) { <-ctx.Done() }
					}
					return services, nil
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- c.maintain(ctx) }()
				<-time.After(4 * time.Second)
				synctest.Wait()
				if !active {
					select {
					case err := <-done:
						if !errors.Is(err, context.DeadlineExceeded) {
							t.Errorf("maintenance returned %v, want deadline error", err)
						}
					default:
						t.Error("maintenance kept running without a storage pass")
					}
					return
				}
				if got := attempts.Load(); got < 3 {
					t.Errorf("effect reconciliation stopped after %d attempts", got)
				}
				if got := strings.Count(logs.String(), "run effect reconciliation timed out during local storage maintenance"); got != 1 {
					t.Errorf("logged %d timeout warnings, want 1", got)
				}
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
		})
	}
}

func TestStorageMaintenanceGoexitStillJoins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exited := make(chan struct{})
		c := openFixture(t, func(_ context.Context, b Binding) (Services, error) {
			services := serviceFixture(b)
			services.Maintain = func(context.Context) {
				defer close(exited)
				runtime.Goexit()
			}
			return services, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.maintain(ctx) }()
		<-exited
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
