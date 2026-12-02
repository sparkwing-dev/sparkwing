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

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

func TestControllerQuiescenceObservesBothWriteSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "controller.db")
	s, err := Open(path)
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

func TestControllerQuiescenceAgreesWithFullScan(t *testing.T) {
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
				passes int
				reaped bool
			}
			create := func() *controller {
				tenant, run, now := quiescencePlanFixture(t, newTestStore(t), plan)
				if grouped {
					cloneQuiescenceRun(t, tenant, run, "waiting", 2, false)
				}
				return &controller{tenant: tenant, run: run, clock: now, actor: controllerJobActor(t, tenant, run)}
			}
			baseline, gated := create(), create()
			initial := *gated.clock
			var gate ControllerQuiescence
			completeAt := 35 + random.IntN(30)
			for second := 1; second <= 120; second++ {
				extraWrite := random.IntN(12) == 0
				projections := make([][]string, 0, 2)
				for _, c := range []*controller{baseline, gated} {
					*c.clock = initial.Add(time.Duration(second) * time.Second)
					ctx := t.Context()
					s := c.tenant.s
					operator := s.AsOperator()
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
					if c == gated && (grouped || extraWrite || c.reaped || second == completeAt) && c.passes != before+1 {
						t.Fatalf("second %d: change or grouped run did not trigger a full sweep", second)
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
					if grouped {
						waiter, err := c.tenant.ReadRun(ctx, "waiting")
						if err != nil {
							t.Fatal(err)
						}
						if time.Duration(second)*time.Second >= time.Duration(queueMS)*time.Millisecond+2*time.Second && waiter.State != runstate.RunFailed {
							t.Fatalf("plan queue timeout late at second %d: %s", second, waiter.State)
						}
						state = append(state, string(waiter.State))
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
			reopened, err := Open(path)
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
