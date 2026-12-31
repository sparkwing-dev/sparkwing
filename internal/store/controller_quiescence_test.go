package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestControllerQuiescenceObservesBothWriteSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	external, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = external.Close() })

	ctx := t.Context()
	if _, err := s.exec(ctx, "INSERT INTO settings(key,value) VALUES('before_gate',?)", []byte("true")); err != nil {
		t.Fatal(err)
	}
	if got := s.controllerWrites.committed.Load(); got != 0 {
		t.Fatalf("write tracking started before the first sweep: %d commits", got)
	}
	var gate ControllerQuiescence
	passes := 0
	sweep := func(context.Context) error {
		passes++
		return nil
	}
	tick := func(want int) {
		t.Helper()
		if err := gate.Sweep(ctx, s, time.Second, sweep); err != nil || passes != want {
			t.Fatalf("sweep count %d, want %d: %v", passes, want, err)
		}
	}
	tick(1)
	tick(1)
	if _, err := s.exec(ctx, "INSERT INTO settings(key,value) VALUES('local',?)", []byte("true")); err != nil {
		t.Fatal(err)
	}
	tick(2)
	tick(2)
	if _, err := external.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('external',?)", []byte("true")); err != nil {
		t.Fatal(err)
	}
	tick(3)
	tick(3)
	if err := s.inTx(ctx, func(tx *storeTx) error {
		var key string
		return tx.QueryRowContext(ctx, "INSERT INTO settings(key,value) VALUES('returning',?) RETURNING key", []byte("true")).Scan(&key)
	}); err != nil {
		t.Fatal(err)
	}
	tick(4)
	tick(4)

	abort := errors.New("rollback")
	if err := s.inTx(ctx, func(tx *storeTx) error {
		if _, err := tx.execContext(ctx, "INSERT INTO settings(key,value) VALUES('rolled_back',?)", []byte("true")); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	tick(4)
}

func TestControllerQuiescenceCannotAcknowledgeOtherWritesDuringPass(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("scope=%t", scoped), func(t *testing.T) {
			s := newTestStore(t)
			var gate ControllerQuiescence
			calls := 0
			sweep := func(ctx context.Context) error {
				calls++
				if calls != 1 {
					return nil
				}
				if !scoped {
					ctx = context.WithValue(ctx, quiescencePassKey{}, (*quiescencePass)(nil))
				}
				_, err := s.exec(ctx, "INSERT INTO settings(key,value) VALUES('racing',?)", []byte("true"))
				return err
			}
			for range 3 {
				if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 2 {
				t.Fatalf("dirty pass caused %d scans, want 2", calls)
			}
		})
	}
}

func TestControllerQuiescenceRefusesACommitAwaitingPublication(t *testing.T) {
	s := newTestStore(t)
	var gate ControllerQuiescence
	calls := 0
	sweep := func(context.Context) error { calls++; return nil }
	tick := func(want int) {
		t.Helper()
		if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil || calls != want {
			t.Fatalf("sweeps = %d, want %d: %v", calls, want, err)
		}
	}
	tick(1)
	tick(1)
	s.controllerWrites.pending.Add(1)
	tick(2)
	s.controllerWrites.committed.Add(1)
	s.controllerWrites.pending.Add(-1)
	tick(3)
	tick(3)
}

func quiescencePlanFixture(t *testing.T, s *Store, plan nodewire.PlanDoc) (*Tenant, string, *time.Time) {
	t.Helper()
	tenant, request, now := planFixtureWithInput(t, runspec.DispatchController, nil, s)
	var err error
	request.Seal.Plan, err = json.Marshal(testBodyPlan(plan))
	if err != nil {
		t.Fatal(err)
	}
	request.Seal.Resolved.Settings, err = settings.ResolvePlan(settings.PlanInputs{Declarations: runspec.CheckoutDeclarations{Version: 1}, Request: request.Seal.Request, Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.AcceptPlan(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	return tenant, request.RunID, now
}

func cloneQuiescenceRun(t *testing.T, tenant *Tenant, from, to string, number int, ready bool) {
	t.Helper()
	rewriteSchemaExec(t, tenant.s.db, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,started_at,log_retention_class,log_retention_days,spec_json,spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,claim_wait_ns,admission,claim_spec_json,lineage_json)
 SELECT team,?,?,pipeline,status,CAST(replace(CAST(request_json AS TEXT),?,?) AS BLOB),request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,started_at,log_retention_class,log_retention_days,CAST(replace(CAST(spec_json AS TEXT),?,?) AS BLOB),spec_hash,sealed_at,plan_json,plan_hash,plan_accepted_generation,claim_wait_ns,admission,claim_spec_json,lineage_json
 FROM runs WHERE team=? AND id=?`, to, number, from, to, from, to, tenant.team, from)
	rewriteSchemaExec(t, tenant.s.db, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,spec_hash,execution_json,expansion,seq,ready_at,queue_started_at)
 SELECT team,?,node_id,CASE WHEN ? THEN status ELSE 'pending' END,spec_json,spec_hash,execution_json,expansion,seq,CASE WHEN ? THEN ready_at END,CASE WHEN ? THEN queue_started_at END
 FROM nodes WHERE team=? AND run_id=?`, to, ready, ready, ready, tenant.team, from)
}

func quiescenceBackgroundWriter(t *testing.T, s *Store) *sql.DB {
	t.Helper()
	var path string
	if err := s.db.QueryRowContext(t.Context(), "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := writer.Close(); err != nil {
			t.Error(err)
		}
	})
	return writer
}

func TestControllerQuiescenceAgreesWithFullScan(t *testing.T) {
	for _, seed := range []uint64{11, 19, 31, 43} {
		random := rand.New(rand.NewPCG(seed, 0))
		delay := time.Duration(1+random.IntN(12)) * time.Second
		t.Run(fmt.Sprintf("retry/%d", seed), func(t *testing.T) { checkQuiescenceDeferredRetry(t, delay) })
		t.Run(fmt.Sprintf("expansion/%d", seed), func(t *testing.T) { checkQuiescenceWaitingExpansion(t, delay) })
	}
	for seed := uint64(1); seed <= 32; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			random := rand.New(rand.NewPCG(seed, 0))
			timeoutMS := int64(45000 + random.IntN(19000))
			plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{
				{ID: "job"},
				{ID: "next", Needs: []string{"job"}},
				{ID: "approval", Approval: &nodewire.ApprovalSpec{TimeoutMS: &timeoutMS}},
			}}
			grouped := seed%4 == 0
			queueMS := int64(1000 * (4 + random.IntN(25)))
			if grouped {
				plan.Concurrency = []nodewire.ConcurrencySpec{{Group: "gate", Scope: new("global"), Capacity: new(1), OnLimit: new("queue"), QueueTimeoutMS: &queueMS}}
			}
			type controller struct {
				tenant *Tenant
				run    string
				clock  *time.Time
				actor  runstate.Actor
				writer *sql.DB
				passes int
				reaped bool
			}
			create := func() *controller {
				tenant, run, now := quiescencePlanFixture(t, newTestStore(t), plan)
				cloneQuiescenceRun(t, tenant, run, "waiting", 2, false)
				actor := controllerJobActor(t, tenant, run, func(c *capability.Capability) {
					c.RootMetered = !grouped
				})
				return &controller{tenant: tenant, run: run, clock: now, actor: actor, writer: quiescenceBackgroundWriter(t, tenant.s)}
			}
			baseline, gated := create(), create()
			initial := *gated.clock
			var gate ControllerQuiescence
			// safety: leave the first half-lease quiet so another write cannot
			// mask a late renewal before testing the independent writer.
			externalAt := 32 + random.IntN(4)
			fundAt := 37 + random.IntN(3)
			drainAt := fundAt + 3
			completeAt := 48 + random.IntN(8)
			cancelAt := 72 + random.IntN(15)
			fundedUntil := initial.Add(time.Duration(completeAt+4) * time.Second)
			drainUntil := initial.Add(time.Duration(completeAt+2) * time.Second)
			for second := 1; second <= 120; second++ {
				extraWrite := second > 40 && random.IntN(12) == 0
				projections := make([][]string, 0, 2)
				for _, c := range []*controller{baseline, gated} {
					*c.clock = initial.Add(time.Duration(second) * time.Second)
					ctx := t.Context()
					s := c.tenant.s
					operator := s.AsOperator()
					if second == externalAt {
						if _, err := c.writer.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('external',?)", []byte("true")); err != nil {
							t.Fatal(err)
						}
					}
					boundChanged := !grouped && (second == fundAt || second == drainAt)
					if boundChanged {
						query, expiry := "UPDATE billing_awards SET stop_reason='funding exhausted',drain_deadline_at=? WHERE team=? AND run_id=? AND node_id='job' AND metered=1", fundedUntil
						if second == drainAt {
							// safety: fixture an in-progress drain close to its generated deadline.
							query, expiry = "UPDATE nodes SET cancel_requested_at=? WHERE team=? AND run_id=? AND node_id='job'", drainUntil.Add(-5*time.Minute)
						}
						result, err := c.writer.ExecContext(ctx, query, expiry.UnixNano(), c.tenant.team, c.run)
						if err != nil {
							t.Fatal(err)
						}
						if rows, err := result.RowsAffected(); rows != 1 || err != nil {
							t.Fatalf("bound update touched %d rows: %v", rows, err)
						}
					}
					cancelled := !grouped && second == cancelAt
					if cancelled {
						if _, err := c.tenant.TransitionRun(ctx, runstate.RunTransition{RunID: "waiting", To: runstate.RunCancelled, Cause: runstate.RunCancel, Actor: controllerActor("waiting"), Reason: "cancel_requested"}); err != nil {
							t.Fatal(err)
						}
					}
					if second == completeAt {
						_, err := c.tenant.TransitionNode(ctx, nodeTransition{
							Ref: runspec.NodeRef{RunID: runspec.RunID(c.run), NodeID: "job"}, To: runstate.NodeSuccess, Cause: runstate.CauseReport, Actor: c.actor, SourceAttempt: sourceAttempt(1),
						})
						if err != nil {
							t.Fatal(err)
						}
					}
					if extraWrite {
						_, err := s.exec(ctx, "INSERT INTO settings(key,value) VALUES('trickle',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", []byte(fmt.Sprint(second)))
						if err != nil {
							t.Fatal(err)
						}
					}
					sweep := func(ctx context.Context) error {
						c.passes++
						_, err := operator.ReconcileControllerRuns(ctx, "", 10)
						return err
					}
					before := c.passes
					var err error
					if c == gated {
						err = gate.Sweep(ctx, s, time.Second, sweep)
					} else {
						err = sweep(ctx)
					}
					if err != nil {
						t.Fatal(err)
					}
					if c == gated && (grouped || extraWrite || c.reaped || second == completeAt || second == externalAt || boundChanged || cancelled) && c.passes != before+1 {
						t.Fatalf("second %d: change or grouped run did not trigger a full sweep", second)
					}
					if !grouped && second >= fundAt && second < completeAt {
						var expires int64
						err := s.db.QueryRowContext(ctx, "SELECT lease_expires_at FROM admission_work WHERE team=? AND run_id=? AND node_id='job'", c.tenant.team, c.run).Scan(&expires)
						want := fundedUntil
						if second >= drainAt {
							want = drainUntil
						}
						if err != nil || expires != want.UnixNano() {
							t.Fatalf("second %d: expected bounded job admission at %v, got %v: %v", second, want, time.Unix(0, expires), err)
						}
					}
					mark := s.controllerWrites.committed.Load()
					if _, err := operator.ReapUnits(ctx, 10); err != nil {
						t.Fatal(err)
					}
					c.reaped = s.controllerWrites.committed.Load() != mark
					snapshot, err := c.tenant.ReadSnapshot(ctx, c.run)
					if err != nil {
						t.Fatal(err)
					}
					state := []string{string(snapshot.Run.State)}
					for _, node := range snapshot.Nodes {
						state = append(state, fmt.Sprintf("%s:%s:%s:%t", node.Ref.NodeID, node.Status, node.Outcome, node.ReadyAt != nil))
						if node.Ref.NodeID == "approval" && time.Duration(second)*time.Second >= time.Duration(timeoutMS)*time.Millisecond+time.Second && node.Status == runstate.StatusApprovalPending {
							t.Fatalf("approval pending more than one tick past %d ms", timeoutMS)
						}
					}
					if snapshot.Run.State == runstate.RunRunning {
						var expires int64
						if err := s.db.QueryRowContext(ctx, "SELECT lease_expires_at FROM admission_work WHERE team=? AND run_id=? AND node_id=''", c.tenant.team, c.run).Scan(&expires); err != nil || expires <= c.clock.UnixNano() {
							t.Fatalf("second %d: lapsed admission: %d, %v", second, expires, err)
						}
					}
					var lapsed int
					if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (
 SELECT lease_expires_at FROM admission_work WHERE team=?
 UNION ALL SELECT lease_expires_at FROM concurrency_holders WHERE team=?
 UNION ALL SELECT lease_expires_at FROM concurrency_waiters WHERE team=?
 ) reservations WHERE lease_expires_at<=?`, c.tenant.team, c.tenant.team, c.tenant.team, c.clock.UnixNano()).Scan(&lapsed); err != nil || lapsed != 0 {
						t.Fatalf("second %d: %d live reservations lapsed: %v", second, lapsed, err)
					}
					waiter, err := c.tenant.ReadSnapshot(ctx, "waiting")
					if err != nil {
						t.Fatal(err)
					}
					if grouped && time.Duration(second)*time.Second >= time.Duration(queueMS)*time.Millisecond+2*time.Second && waiter.Run.State != runstate.RunFailed {
						t.Fatalf("plan queue timeout late at second %d: %s", second, waiter.Run.State)
					}
					if !grouped && second >= cancelAt && waiter.Run.State != runstate.RunCancelled {
						t.Fatalf("cancelled run remained %s", waiter.Run.State)
					}
					if !grouped && waiter.Run.State == runstate.RunRunning {
						var expires int64
						err := s.db.QueryRowContext(ctx, "SELECT lease_expires_at FROM admission_work WHERE team=? AND run_id='waiting' AND node_id=''", c.tenant.team).Scan(&expires)
						left := time.Unix(0, expires).Sub(*c.clock)
						if err != nil || left < controllerOwnedHorizon/2 {
							t.Fatalf("second %d: renewed after the documented lead, %v left: %v", second, left, err)
						}
					}
					state = append(state, string(waiter.Run.State))
					for _, node := range waiter.Nodes {
						state = append(state, fmt.Sprintf("%s:%s:%s:%t", node.Ref.NodeID, node.Status, node.Outcome, node.ReadyAt != nil))
					}
					projections = append(projections, state)
				}
				if !reflect.DeepEqual(projections[0], projections[1]) {
					t.Fatalf("second %d: full=%v gated=%v", second, projections[0], projections[1])
				}
			}
			if !grouped && gated.passes >= baseline.passes/2 {
				t.Fatalf("gate ran %d full passes of %d possible", gated.passes, baseline.passes)
			}
		})
	}
}

func TestControllerQuiescenceRetriesAnExpansionWaitingForAdmission(t *testing.T) {
	checkQuiescenceWaitingExpansion(t, time.Second)
}

func checkQuiescenceWaitingExpansion(t *testing.T, delay time.Duration) {
	t.Helper()
	for _, gated := range []bool{false, true} {
		plan := nodewire.PlanDoc{
			Concurrency: []nodewire.ConcurrencySpec{{Group: "expand", Scope: new("global"), Capacity: new(1), OnLimit: new("queue")}},
			Jobs:        []nodewire.JobSpec{{ID: "job", Closures: nodewire.ClosureSpec{Generate: []string{"children"}}}},
		}
		tenant, run, now := quiescencePlanFixture(t, newTestStore(t), plan)
		s, ctx := tenant.s, t.Context()
		cloneQuiescenceRun(t, tenant, run, "waiting", 2, false)
		rewriteSchemaExec(t, s.db, "UPDATE nodes SET status='done',outcome='success',finished_at=?,expansion=? WHERE team=? AND run_id='waiting' AND node_id='job'",
			now.UnixNano(), runstate.ExpansionExpected, tenant.team)
		var gate ControllerQuiescence
		passes := 0
		tick := func(waiting bool) {
			t.Helper()
			before := passes
			sweep := func(ctx context.Context) error {
				passes++
				_, err := s.AsOperator().ReconcileControllerRuns(ctx, "", 10)
				if pass := quiescencePassFrom(ctx); waiting && pass != nil && (!pass.retry || !pass.decisions) {
					t.Fatalf("expansion plan wait recorded admission=%t decision=%t", pass.retry, pass.decisions)
				}
				return err
			}
			var err error
			if gated {
				err = gate.Sweep(ctx, s, time.Second, sweep)
			} else {
				err = sweep(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if passes != before+1 {
				t.Fatal("waiting expansion missed its sweep")
			}
			if waiting {
				var granted bool
				err := s.db.QueryRowContext(ctx, "SELECT granted=1 FROM admission_work WHERE team=? AND run_id='waiting' AND node_id=''", tenant.team).Scan(&granted)
				if err != nil || granted {
					t.Fatalf("expansion should be waiting for plan admission: granted=%t: %v", granted, err)
				}
			}
			var evals int
			err = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM eval_units WHERE team=? AND run_id='waiting'", tenant.team).Scan(&evals)
			want := 1
			if waiting {
				want = 0
			}
			if err != nil || evals != want {
				t.Fatalf("gated=%t waiting=%t evaluation count %d, want %d: %v", gated, waiting, evals, want, err)
			}
		}
		tick(true)
		*now = now.Add(time.Second)
		tick(true)
		*now = now.Add(delay)
		if _, err := tenant.TransitionRun(ctx, runstate.RunTransition{RunID: runspec.RunID(run), To: runstate.RunCancelled, Cause: runstate.RunCancel, Actor: controllerActor(run), Reason: "cancel_requested"}); err != nil {
			t.Fatal(err)
		}
		tick(false)
	}
}

func TestControllerQuiescenceRetriesDeferredReuse(t *testing.T) {
	checkQuiescenceDeferredRetry(t, time.Second)
}

func checkQuiescenceDeferredRetry(t *testing.T, delay time.Duration) {
	t.Helper()
	for _, gated := range []bool{false, true} {
		s, ctx := newTestStore(t), t.Context()
		jobs := []nodewire.JobSpec{{ID: "job"}, {ID: "failed", Needs: []string{"job"}}}
		tenant, sourceRun, _ := quiescencePlanFixture(t, s, nodewire.PlanDoc{Jobs: jobs})
		source := seedRetrySource(t, tenant, sourceRun, jobs, true)
		run := source.retry(t, "failed")
		now := s.now()
		s.clock = func() time.Time { return now }
		rewriteSchemaExec(t, s.db, "UPDATE runs SET status='running',started_at=? WHERE team=? AND id=?", now.UnixNano(), tenant.team, run)
		actor := controllerActor(run)
		if err := s.inTx(ctx, func(ctxTx *storeTx) error {
			_, err := tenant.admitWorkTx(ctx, ctxTx, runstate.CapacityBinding{RunID: run}, actor, claimSpecLoader(ctx, ctxTx, tenant.team, run))
			return err
		}); err != nil {
			t.Fatal(err)
		}

		var gate ControllerQuiescence
		tick := func(sweep func(context.Context) error) {
			t.Helper()
			var err error
			if gated {
				err = gate.Sweep(ctx, s, time.Second, sweep)
			} else {
				err = sweep(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		ref := runspec.NodeRef{RunID: runspec.RunID(run), NodeID: "job"}
		// safety: settlement on the claim/report path has no blob reader. Keep
		// that transaction shape for the first visit, then supply a full sweep.
		tick(func(ctx context.Context) error {
			if gated && quiescencePassFrom(ctx) == nil {
				t.Fatal("test store did not track the first sweep")
			}
			return s.inTx(ctx, func(tx *storeTx) error {
				if err := settleControllerTx(ctx, tx, tenant.team, run, tx.now(ctx)); err != nil {
					return err
				}
				return renewCapacityTx(ctx, tx, tenant.team, run, "", tx.now(ctx).Add(controllerOwnedHorizon))
			})
		})
		before, err := tenant.ReadNode(ctx, ref)
		if err != nil || before.Status != runstate.StatusPending || before.ReadyAt != nil {
			t.Fatalf("gated=%t reuse should be deferred without blob I/O: %+v, %v", gated, before, err)
		}
		now = now.Add(delay)
		tick(func(ctx context.Context) error {
			_, err := s.AsOperator().ReconcileControllerRuns(ctx, "", 10)
			return err
		})
		reused, err := tenant.ReadNode(ctx, ref)
		if err != nil || reused.Outcome != runstate.NodeSuccess || reused.Attempt != 0 || reused.OutputRecord == nil || reused.ManifestRecord == nil {
			t.Fatalf("gated=%t deferred reuse did not finish on the next sweep: %+v, %v", gated, reused, err)
		}
	}
}

func TestControllerQuiescenceBoundsIdleStatements(t *testing.T) {
	for _, runs := range []int{1, 128} {
		t.Run(fmt.Sprint(runs), func(t *testing.T) {
			trace := new(StatementTrace)
			s := OpenTracedSQLiteForTest(t, filepath.Join(t.TempDir(), "store.db"), trace)
			tenant, run, now := quiescencePlanFixture(t, s, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "waiting"}}})
			for i := 1; i < runs; i++ {
				cloneQuiescenceRun(t, tenant, run, fmt.Sprintf("copy-%03d", i), i+1, true)
			}
			var gate ControllerQuiescence
			sweep := func(ctx context.Context) error {
				page, err := s.AsOperator().ReconcileControllerRuns(ctx, "", 200)
				if err == nil && len(page) != runs {
					t.Fatalf("sweep visited %d runs, want %d", len(page), runs)
				}
				return err
			}
			for range 2 {
				if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil {
					t.Fatal(err)
				}
				*now = now.Add(time.Second)
			}
			trace.Take()
			trace.Enabled.Store(true)
			if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil {
				t.Fatal(err)
			}
			trace.Enabled.Store(false)
			if got := trace.Take(); got.Statements != 1 || got.Transactions != 0 {
				t.Fatalf("%d idle runs took %d statements in %d write transactions", runs, got.Statements, got.Transactions)
			}
		})
	}
}

func TestControllerReservationCrashWindow(t *testing.T) {
	for _, untilCrash := range []time.Duration{0, controllerOwnedHorizon/2 - time.Second} {
		t.Run(untilCrash.String(), func(t *testing.T) {
			s := newTestStore(t)
			tenant, run, now := quiescencePlanFixture(t, s, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "waiting"}}})
			var gate ControllerQuiescence
			sweep := func(ctx context.Context) error {
				_, err := s.AsOperator().ReconcileControllerRuns(ctx, "", 10)
				return err
			}
			if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil {
				t.Fatal(err)
			}
			initial := *now
			*now = initial.Add(untilCrash)
			if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil {
				t.Fatal(err)
			}
			var path string
			if err := s.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
				t.Fatal(err)
			}
			var before int64
			if err := s.db.QueryRow(`SELECT arrived_at FROM admission_work WHERE team=? AND run_id=? AND node_id=''`, tenant.team, run).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			reopened.clock = func() time.Time { return *now }
			var expiry int64
			if err := reopened.db.QueryRow(`SELECT lease_expires_at FROM admission_work WHERE team=? AND run_id=? AND node_id=''`, tenant.team, run).Scan(&expiry); err != nil {
				t.Fatal(err)
			}
			expires := time.Unix(0, expiry)
			if keep := expires.Sub(*now); keep < controllerOwnedHorizon/2 || keep > controllerOwnedHorizon || !expires.Equal(initial.Add(controllerOwnedHorizon)) {
				t.Fatalf("reservation survived %s after stopping", keep)
			}
			for _, offset := range []time.Duration{-time.Nanosecond, 0} {
				*now = expires.Add(offset)
				tx, err := reopened.beginSnapshotReadTx(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				live, err := capacityWorkLiveTx(t.Context(), tx, tenant.team, runstate.CapacityBinding{RunID: run}, expiry)
				rollbackOrLog(tx)
				if err != nil || live != (offset < 0) {
					t.Fatalf("at expiry offset %s: live=%t err=%v", offset, live, err)
				}
			}
			if _, err := reopened.AsOperator().ReconcileControllerRuns(t.Context(), "", 10); err != nil {
				t.Fatal(err)
			}
			var arrival int64
			if err := reopened.db.QueryRow(`SELECT arrived_at FROM admission_work WHERE team=? AND run_id=? AND node_id=''`, tenant.team, run).Scan(&arrival); err != nil || arrival <= before {
				t.Fatalf("expired reservation kept queue arrival %d, before %d: %v", arrival, before, err)
			}
		})
	}
}

func TestControllerQuiescenceRenewsActiveJobGroupEachTick(t *testing.T) {
	s := newTestStore(t)
	plan := nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "job", Concurrency: []nodewire.ConcurrencySpec{
		{Group: "capacity", Scope: new("global"), Capacity: new(1)},
	}}}}
	tenant, run, now := quiescencePlanFixture(t, s, plan)
	var gate ControllerQuiescence
	passes := 0
	tick := func(want int) {
		t.Helper()
		*now = now.Add(time.Second)
		err := gate.Sweep(t.Context(), s, time.Second, func(ctx context.Context) error {
			passes++
			_, err := s.AsOperator().ReconcileControllerRuns(ctx, "", 10)
			return err
		})
		if err != nil || passes != want {
			t.Fatalf("sweeps=%d, want %d: %v", passes, want, err)
		}
	}
	tick(1)
	tick(1)
	controllerJobActor(t, tenant, run)
	tick(2)
	tick(3)
}

func TestControllerQuiescenceRenewsAtHalfTheAdmissionHorizon(t *testing.T) {
	s := newTestStore(t)
	tenant, run, now := quiescencePlanFixture(t, s, nodewire.PlanDoc{Jobs: []nodewire.JobSpec{{ID: "waiting"}}})
	start := *now
	var gate ControllerQuiescence
	passes := 0
	sweep := func(ctx context.Context) error {
		passes++
		_, err := s.AsOperator().ReconcileControllerRuns(ctx, "", 10)
		return err
	}
	for _, elapsed := range []time.Duration{0, controllerOwnedHorizon/2 - time.Second, controllerOwnedHorizon / 2} {
		*now = start.Add(elapsed)
		if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil {
			t.Fatal(err)
		}
		want := 1
		expiry := start.Add(controllerOwnedHorizon)
		if elapsed == controllerOwnedHorizon/2 {
			want++
			expiry = expiry.Add(elapsed)
		}
		var expires int64
		err := s.db.QueryRow(`SELECT lease_expires_at FROM admission_work WHERE team=? AND run_id=? AND node_id=''`, tenant.team, run).Scan(&expires)
		if err != nil || passes != want || expires != expiry.UnixNano() {
			t.Fatalf("elapsed %v: passes=%d expiry=%s err=%v, want %d passes and expiry=%s", elapsed, passes, time.Unix(0, expires), err, want, expiry)
		}
	}
}

func TestControllerQuiescenceRetriesUnsettledPassAndReplacedConnection(t *testing.T) {
	s := newTestStore(t)
	var gate ControllerQuiescence
	calls := 0
	sweep := func(ctx context.Context) error {
		calls++
		if calls == 1 {
			quiescencePassFrom(ctx).retryNextTick()
		}
		return nil
	}
	tick := func(want int) {
		t.Helper()
		if err := gate.Sweep(t.Context(), s, time.Second, sweep); err != nil || calls != want {
			t.Fatalf("sweeps=%d want=%d err=%v", calls, want, err)
		}
	}
	tick(1)
	tick(2)
	tick(2)
	s.db.SetMaxIdleConns(0)
	tick(3)
}
