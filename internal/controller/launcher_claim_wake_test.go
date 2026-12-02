package controller

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/admission"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type launcherMissedWake struct{ ClaimWake }

func (w launcherMissedWake) NextCommit() <-chan struct{} { return make(chan struct{}) }

func TestCloudLauncherClaimWakesOnCommitAndRecoversMissedSignal(t *testing.T) {
	for _, readyAfter := range []time.Duration{time.Millisecond, time.Second} {
		t.Run(readyAfter.String(), func(t *testing.T) {
			for _, signal := range []bool{true, false} {
				t.Run(map[bool]string{true: "commit", false: "missed commit"}[signal], func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						f := newClaimHoldFixture(t, nil)
						f.raw = engineHTTPRoot(t, f.e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
						engineSQL(t, f.e.Store, `UPDATE runs SET dispatch='controller'`)
						tenant, err := f.e.Store.ForTeam(t.Context(), "a")
						if err != nil {
							t.Fatal(err)
						}
						if _, err := tenant.RecordCreditGrant(t.Context(), store.CreditGrantRequest{Kind: store.CreditGrantFree, AmountMicro: 100 * store.MicroCreditsPerCredit, Reference: "wake", CreatedBy: "fixture"}); err != nil {
							t.Fatal(err)
						}
						if !signal {
							f.e.launcherWake = launcherMissedWake{ClaimWake: f.e.Store}
						}
						const poll = 5 * time.Second
						done := f.claim(t.Context(), "/api/v1/launcher/claim", poll)
						synctest.Wait()
						select {
						case w := <-done:
							t.Fatalf("empty claim did not hold: %d %s", w.Code, w.Body.String())
						default:
						}
						time.Sleep(readyAfter)
						started := time.Now()
						if _, err := tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Actor: engineActor(f.owner)}); err != nil {
							t.Fatal(err)
						}
						if !signal {
							time.Sleep(poll - readyAfter)
							if unit := claimedJob(t, <-done); unit != nil {
								t.Fatal("missed signal unexpectedly awarded before the rescan")
							}
							done = f.claim(t.Context(), "/api/v1/launcher/claim", poll)
						}
						unit := claimedJob(t, <-done)
						if unit == nil || unit.JobID != "job" || unit.Delivery != capability.DeliveryBootstrap || unit.Capability == "" {
							t.Fatalf("wake lost fenced bootstrap award: %+v", unit)
						}
						want := time.Duration(0)
						if !signal {
							want = poll - readyAfter
						}
						elapsed := time.Since(started)
						t.Logf("real readiness commit to claim=%s", elapsed)
						if signal {
							expected := max(250*time.Millisecond-readyAfter, 0)
							if elapsed != expected {
								t.Fatalf("ready to claim=%s, want %s", elapsed, expected)
							}
						}
						if !signal && elapsed != want {
							t.Fatalf("missed signal recovery=%s, want %s", elapsed, want)
						}
					})
				})
			}
		})
	}
}

type launcherSearchProbe struct {
	ClaimWake
	searches []time.Time
}

func (p *launcherSearchProbe) NextCommit() <-chan struct{} {
	p.searches = append(p.searches, time.Now())
	return p.ClaimWake.NextCommit()
}

func TestCloudLauncherHeldSearchCoalescesCommits(t *testing.T) {
	for _, commits := range []int{0, 49} {
		t.Run(map[bool]string{true: "commit_every_100ms", false: "idle"}[commits > 0], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newClaimHoldFixture(t, nil)
				f.raw = engineHTTPRoot(t, f.e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
				probe := &launcherSearchProbe{ClaimWake: f.e.Store}
				f.e.launcherWake = probe
				start := time.Now()
				done := f.claim(t.Context(), "/api/v1/launcher/claim", 5*time.Second)
				synctest.Wait()
				for range commits {
					time.Sleep(100 * time.Millisecond)
					if err := f.e.Store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "root", Kinds: []capability.UnitKind{capability.UnitNode}}); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				if unit := claimedJob(t, <-done); unit != nil {
					t.Fatal("unrelated commits awarded work")
				}
				t.Logf("commits=%d searches=%d held=%s", commits, len(probe.searches), time.Since(start))
				if time.Since(start) != 5*time.Second {
					t.Fatal("commit throttle changed hold deadline")
				}
				if commits == 0 && len(probe.searches) != 1 {
					t.Fatalf("idle searches=%d", len(probe.searches))
				}
				if commits > 0 && (len(probe.searches) < 2 || len(probe.searches) > 20) {
					t.Fatalf("49 commits caused %d searches, want 2..20", len(probe.searches))
				}
				for i := 1; i < len(probe.searches); i++ {
					if gap := probe.searches[i].Sub(probe.searches[i-1]); gap < 250*time.Millisecond {
						t.Fatalf("commit searches separated by %s", gap)
					}
				}
			})
		})
	}
}

func TestCloudLauncherCommitThrottleHonorsCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newClaimHoldFixture(t, nil)
		f.raw = engineHTTPRoot(t, f.e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
		probe := &launcherSearchProbe{ClaimWake: f.e.Store}
		f.e.launcherWake = probe
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := f.claim(ctx, "/api/v1/launcher/claim", 5*time.Second)
		synctest.Wait()
		time.Sleep(100 * time.Millisecond)
		if err := f.e.Store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "root", Kinds: []capability.UnitKind{capability.UnitNode}}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		cancel()
		<-done
		if len(probe.searches) != 1 {
			t.Fatalf("commit bypassed the throttle before cancellation: %d searches", len(probe.searches))
		}
	})
}

func fundHeldCloudClaim(t *testing.T, s *store.Store, team store.Team) *store.Tenant {
	t.Helper()
	tenant, err := s.ForTeam(t.Context(), team)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenant.RecordCreditGrant(t.Context(), store.CreditGrantRequest{Kind: store.CreditGrantFree, AmountMicro: 100 * store.MicroCreditsPerCredit, Reference: "wake-" + string(team), CreatedBy: "fixture"}); err != nil {
		t.Fatal(err)
	}
	return tenant
}

func addHeldCloudTeam(t *testing.T, e *engineFixture, ready time.Time, execution []byte) *store.Tenant {
	t.Helper()
	engineSQL(t, e.Store, `INSERT INTO teams(name,created_at,updated_at,next_run_number) VALUES ('b',1,1,2)`)
	engineSQL(t, e.Store, `INSERT INTO runs(team,id,number,pipeline,status,request_json,request_hash,request_sealed_at,repo_key,dispatch,intake_mode,created_principal,created_at,lineage_json,log_retention_class,log_retention_days) SELECT 'b','second',1,pipeline,'running',CAST(REPLACE(REPLACE(CAST(request_json AS TEXT),'"run"','"second"'),'"team":"a"','"team":"b"') AS BLOB),request_hash,request_sealed_at,repo_key,'controller',intake_mode,created_principal,created_at,lineage_json,log_retention_class,log_retention_days FROM runs WHERE team='a' AND id='run'`)
	engineSQL(t, e.Store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,queue_started_at,spec_json,execution_json) VALUES ('b','second','job','pending',?,?,?,?)`, ready.UnixNano(), ready.UnixNano(), []byte(`{"id":"job"}`), execution)
	engineAcceptedFixturePlan(t, e, "b", "second")
	engineSQL(t, e.Store, `UPDATE runs SET plan_accepted_generation=1 WHERE team='b' AND id='second'`)
	return fundHeldCloudClaim(t, e.Store, "b")
}

func TestCloudLauncherHeldClaimWakesForFutureReadyJob(t *testing.T) {
	for _, due := range []time.Duration{50 * time.Millisecond, 700 * time.Millisecond} {
		t.Run(due.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newClaimHoldFixture(t, nil, teststore.WithClock(time.Now))
				f.raw = engineHTTPRoot(t, f.e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
				probe := &launcherSearchProbe{ClaimWake: f.e.Store}
				f.e.launcherWake = probe
				start := time.Now()
				fundHeldCloudClaim(t, f.e.Store, "a")
				engineSQL(t, f.e.Store, `UPDATE runs SET dispatch='controller' WHERE team='a' AND id='run'`)
				ready := start.Add(due).UnixNano()
				engineSQL(t, f.e.Store, `UPDATE nodes SET ready_at=?,queue_started_at=? WHERE team='a' AND run_id='run'`, ready, ready)
				engineSQL(t, f.e.Store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,execution_json) VALUES ('a','run','different-runner','pending',?,?,?)`, start.Add(30*time.Millisecond).UnixNano(), []byte(`{"id":"different-runner"}`), []byte(`{"requires":{"set":true,"value":["name=unavailable"]}}`))
				engineAcceptedFixturePlan(t, f.e, "a", "run", "job", "different-runner")
				addHeldCloudTeam(t, f.e, start.Add(10*time.Millisecond), []byte(`{}`))
				request, err := json.Marshal(map[string]any{
					"runner_version": "v1", "kinds": []string{"node"}, "job_namespace": "jobs",
					"excluded_team_labels": []string{admission.TeamNodeValue("jobs", "b")},
				})
				if err != nil {
					t.Fatal(err)
				}
				unit := claimedJob(t, <-f.claimWithBody(t.Context(), "/api/v1/launcher/claim", 5*time.Second, string(request)))
				want := max(due, cloudClaimSearchInterval)
				if unit == nil || unit.RunID != "run" || unit.JobID != "job" || len(probe.searches) != 2 || time.Since(start) != want {
					t.Fatalf("future job awarded=%t searches=%d elapsed=%s want=%s", unit != nil, len(probe.searches), time.Since(start), want)
				}
			})
		})
	}
}

func TestCloudLauncherHeldClaimSettlesAnotherTeamsGroupWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newClaimHoldFixture(t, nil, teststore.WithClock(time.Now))
		f.raw = engineHTTPRoot(t, f.e, "", "launcher", []capability.Grant{capability.ClaimsLaunch})
		probe := &launcherSearchProbe{ClaimWake: f.e.Store}
		f.e.launcherWake = probe
		start := time.Now()
		b := addHeldCloudTeam(t, f.e, start, []byte(`{"concurrency":[{"group":"held","scope":"global","capacity":1,"cost":1,"on_limit":"queue","queue_timeout_ms":2000}]}`))
		engineSQL(t, f.e.Store, `UPDATE nodes SET group_wait_started_at=? WHERE team='b' AND run_id='second' AND node_id='job'`, start.UnixNano())
		engineSQL(t, f.e.Store, `INSERT INTO nodes(team,run_id,node_id,status,spec_json,execution_json,seq) VALUES ('b','second','holder','pending',?,?,1)`, []byte(`{"id":"holder"}`), []byte(`{}`))
		engineAcceptedFixturePlan(t, f.e, "b", "second", "job", "holder")
		key := runspec.ConcurrencyKey("job", "global", "", "held")
		engineSQL(t, f.e.Store, `INSERT INTO concurrency_entries(team,key,capacity,updated_at) VALUES ('b',?,1,1)`, key)
		engineSQL(t, f.e.Store, `INSERT INTO concurrency_holders(team,key,holder_id,run_id,node_id,claimed_at,lease_expires_at,cost,declared_capacity,generation) VALUES ('b',?,'second/holder','second','holder',1,?,1,1,1)`, key, start.Add(time.Minute).UnixNano())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := f.claim(ctx, "/api/v1/launcher/claim", 5*time.Second)
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		row, err := b.ReadNode(t.Context(), runspec.NodeRef{RunID: "second", NodeID: "job"})
		if err != nil || row.Outcome != runstate.NodeFailed || len(probe.searches) != 2 || !probe.searches[1].Equal(start.Add(2*time.Second)) {
			t.Fatalf("cross-team timeout at %s: outcome=%q searches=%v err=%v", time.Since(start), row.Outcome, probe.searches, err)
		}
		cancel()
		<-done
	})
}
