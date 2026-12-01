package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/limits"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type heldSnapshotFixture struct {
	server    *serverFixture
	tenant    *store.Tenant
	owner     capability.Principal
	bearer    string
	http      *http.Client
	url       string
	host      *client.LocalHostClient
	heldReads *atomic.Int64
	firstWait <-chan struct{}
}

// hack: inside a synctest bubble the in-memory transport keeps every goroutine in the bubble,
// so a held read's clock is fake and a wake is told apart from its bound exactly.
func newHeldSnapshotFixture(t *testing.T, configure func(*serverFixture), opts ...store.Option) heldSnapshotFixture {
	t.Helper()
	return newHeldSnapshotFixtureOn(t, openEngineSQLite, configure, opts...)
}

type storeOpener = func(*testing.T, ...store.Option) *store.Store

func newHeldSnapshotFixtureOn(t *testing.T, open storeOpener, configure func(*serverFixture), opts ...store.Option) heldSnapshotFixture {
	t.Helper()
	server, _, tenant, owner, bearer := localHostAwardFixtureOn(t, open, opts...)
	if configure != nil {
		configure(server)
	}
	transport := &http.Client{Transport: localHostRoundTripper{server.Handler()}}
	reads := new(atomic.Int64)
	firstWait := make(chan struct{})
	server.snapshotHolds.observeRead = func(waiting bool) {
		if reads.Add(1) == 1 && waiting {
			close(firstWait)
		}
	}
	return newHeldSnapshotClient(t, heldSnapshotFixture{
		server: server, tenant: tenant, owner: owner, bearer: bearer, http: transport, url: "http://local",
		heldReads: reads, firstWait: firstWait,
	})
}

func newHeldSnapshotClient(t *testing.T, f heldSnapshotFixture) heldSnapshotFixture {
	t.Helper()
	host, err := client.NewLocalHostClient(client.EngineOptions{URL: f.url, HTTP: f.http, Bearer: func(context.Context) (string, error) { return f.bearer, nil }}, "run")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	f.host = host
	return f
}

func (f heldSnapshotFixture) version(t *testing.T) string {
	t.Helper()
	snapshot, err := f.host.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	return localhostwire.SnapshotVersion(snapshot)
}

type heldAnswer struct {
	snapshot runstate.RunSnapshot
	version  string
	modified bool
	err      error
	waited   time.Duration
}

func (f heldSnapshotFixture) hold(ctx context.Context, after string, wait time.Duration) <-chan heldAnswer {
	answers := make(chan heldAnswer, 1)
	go func() {
		started := time.Now()
		snapshot, version, modified, err := f.host.WaitSnapshot(ctx, "run", after, wait)
		answers <- heldAnswer{snapshot, version, modified, err, time.Since(started)}
	}()
	return answers
}

func (f heldSnapshotFixture) held() int {
	h := f.server.snapshotHolds
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held
}

func (f heldSnapshotFixture) acceptJobs(t *testing.T, ids ...string) {
	t.Helper()
	plan := nodewire.PlanDoc{}
	for _, id := range ids {
		plan.Jobs = append(plan.Jobs, nodewire.JobSpec{ID: id, Steps: []nodewire.StepSpec{{ID: "body"}}})
	}
	acceptCapacityDocument(t, f.server, f.tenant, f.owner, plan)
}

func (f heldSnapshotFixture) ready(t *testing.T, job string) {
	t.Helper()
	actor := engineActor(capability.Authorized{Principal: f.owner, Binding: f.owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}})
	if _, err := f.tenant.TransitionNode(t.Context(), store.ReadyNode{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(job)}, Actor: actor}); err != nil {
		t.Fatal(err)
	}
}

func (f heldSnapshotFixture) revokeOwner(t *testing.T) {
	t.Helper()
	_, admin, err := teststore.ProvisionCredential(t.Context(), f.server.store, capability.ProvisionSpec{Kind: capability.ProvisionMember, Team: "a", Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "revoker"}, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.TeamAdmin}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.tenant.RevokeAuthority(t.Context(), runstate.Actor{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: admin.Prefix}}, f.owner.Authority); err != nil {
		t.Fatal(err)
	}
}

func (f heldSnapshotFixture) rawHold(t *testing.T, after string) int {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.url+"/api/v1/runs/run/local-host/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+f.bearer)
	r.Header.Set("If-None-Match", `"`+after+`"`)
	r.Header.Set(localhostwire.SnapshotWaitHeader, strconv.Itoa(20_000))
	response, err := f.http.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func TestHeldOwnerSnapshotAnswersNotModifiedAtItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil)
		after := f.version(t)
		answer := <-f.hold(t.Context(), after, 300*time.Millisecond)
		if answer.err != nil || answer.modified || answer.version != after || answer.waited != 300*time.Millisecond {
			t.Fatalf("unchanged hold: modified=%v version=%q waited=%s err=%v", answer.modified, answer.version, answer.waited, answer.err)
		}
		if held := f.held(); held != 0 {
			t.Fatalf("%d holds remain", held)
		}
	})
}

func TestHeldOwnerSnapshotAnswersAStaleVersionAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil)
		answer := <-f.hold(t.Context(), "stale", 20*time.Second)
		if answer.err != nil || !answer.modified || answer.waited != 0 || answer.snapshot.Run.ID != "run" || answer.version != f.version(t) {
			t.Fatalf("stale hold: %+v", answer)
		}
	})
}

func TestHeldOwnerSnapshotWakesWhenTheRunCommits(t *testing.T) {
	heldHeldOwnerSnapshotWakesWhenTheRunCommits(t, openEngineSQLite)
}

func heldHeldOwnerSnapshotWakesWhenTheRunCommits(t *testing.T, open storeOpener) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixtureOn(t, open, nil)
		after := f.version(t)
		answers := f.hold(t.Context(), after, 20*time.Second)
		synctest.Wait()
		f.acceptJobs(t, "build")
		answer := <-answers
		if answer.err != nil || !answer.modified || answer.waited > snapshotReadPace || len(answer.snapshot.Nodes) != 1 || answer.version == after {
			t.Fatalf("commit hold: modified=%v waited=%s nodes=%d err=%v", answer.modified, answer.waited, len(answer.snapshot.Nodes), answer.err)
		}
	})
}

func TestHeldOwnerSnapshotMissesNoCommitRacingItsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil)
		jobs := make([]string, 30)
		for i := range jobs {
			jobs[i] = fmt.Sprint("job-", i)
		}
		f.acceptJobs(t, jobs...)
		for _, job := range jobs {
			after := f.version(t)
			answers := f.hold(t.Context(), after, 10*time.Second)
			f.ready(t, job)
			if answer := <-answers; answer.err != nil || !answer.modified || answer.waited > snapshotReadPace || answer.version == after {
				t.Fatalf("%s: commit racing the hold was missed: waited=%s err=%v", job, answer.waited, answer.err)
			}
		}
	})
}

func TestHeldOwnerSnapshotAnswersWhenTheRunIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil)
		answers := f.hold(t.Context(), f.version(t), 20*time.Second)
		synctest.Wait()
		_, member, err := teststore.ProvisionCredential(t.Context(), f.server.store, capability.ProvisionSpec{Kind: capability.ProvisionMember, Team: "a", Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "canceller"}, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.RunsControl}})
		if err != nil {
			t.Fatal(err)
		}
		actor := runstate.Actor{Kind: runstate.ActorOperator, Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: member.Prefix}, CapabilityPrefix: member.Prefix}
		if _, err := f.tenant.TransitionRun(t.Context(), runstate.RunTransition{RunID: "run", To: runstate.RunCancelled, Cause: runstate.RunCancel, Actor: actor, Reason: "requested"}); err != nil {
			t.Fatal(err)
		}
		answer := <-answers
		if answer.err != nil || !answer.modified || answer.waited > snapshotReadPace || answer.snapshot.Run.CancelRequestedAt == nil {
			t.Fatalf("cancellation hold: modified=%v waited=%s err=%v", answer.modified, answer.waited, answer.err)
		}
	})
}

func TestHeldOwnerSnapshotEndsWhenOwnerAuthorityIsRevoked(t *testing.T) {
	heldHeldOwnerSnapshotEndsWhenOwnerAuthorityIsRevoked(t, openEngineSQLite)
}

func heldHeldOwnerSnapshotEndsWhenOwnerAuthorityIsRevoked(t *testing.T, open storeOpener) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixtureOn(t, open, nil)
		answers := f.hold(t.Context(), f.version(t), 20*time.Second)
		synctest.Wait()
		f.revokeOwner(t)
		answer := <-answers
		var failure *apierr.Error
		if !errors.As(answer.err, &failure) || failure.Code != hosterr.Unauthenticated && failure.Code != hosterr.Forbidden || answer.waited != 0 {
			t.Fatalf("revoked owner hold: waited=%s err=%v", answer.waited, answer.err)
		}
		if held := f.held(); held != 0 {
			t.Fatalf("%d holds remain", held)
		}
	})
}

func TestHeldOwnerSnapshotEndsWithItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil)
		ctx, cancel := context.WithCancel(t.Context())
		answers := f.hold(ctx, f.version(t), 20*time.Second)
		synctest.Wait()
		cancel()
		if answer := <-answers; !errors.Is(answer.err, context.Canceled) || answer.waited != 0 {
			t.Fatalf("cancelled caller: waited=%s err=%v", answer.waited, answer.err)
		}
		synctest.Wait()
		if held := f.held(); held != 0 {
			t.Fatalf("%d holds remain", held)
		}
	})
}

func TestHeldOwnerSnapshotsPastTheCapAnswerAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, func(s *serverFixture) { s.snapshotHolds = newSnapshotHolds(1, 1) })
		after := f.version(t)
		ctx, cancel := context.WithCancel(t.Context())
		first := f.hold(ctx, after, 20*time.Second)
		synctest.Wait()
		if answer := <-f.hold(t.Context(), after, 20*time.Second); answer.err != nil || answer.modified || answer.waited != 0 {
			t.Fatalf("read past the cap was held: modified=%v waited=%s err=%v", answer.modified, answer.waited, answer.err)
		}
		if held := f.held(); held != 1 {
			t.Fatalf("held reads = %d, want the first still held", held)
		}
		cancel()
		<-first
	})
}

func TestHeldOwnerSnapshotIsReleasedWhenTheControllerStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil)
		after := f.version(t)
		statuses := make(chan int, 1)
		go func() { statuses <- f.rawHold(t, after) }()
		synctest.Wait()
		started := time.Now()
		f.server.snapshotHolds.close()
		if status := <-statuses; status != http.StatusServiceUnavailable || time.Since(started) != 0 {
			t.Fatalf("stopping controller answered HTTP %d after %s", status, time.Since(started))
		}
		if status := f.rawHold(t, after); status != http.StatusNotModified || time.Since(started) != 0 {
			t.Fatalf("read after stop: HTTP %d after %s", status, time.Since(started))
		}
	})
}

// hack: a ready job held for a live preferred runner, on a store whose clock runs so placement clocks pass.
func preferredRunnerFixture(t *testing.T, hold, liveness time.Duration) (heldSnapshotFixture, runstate.RunSnapshot) {
	t.Helper()
	return preferredRunnerFixtureOn(t, openEngineSQLite, hold, liveness)
}

func preferredRunnerFixtureOn(t *testing.T, open storeOpener, hold, liveness time.Duration) (heldSnapshotFixture, runstate.RunSnapshot) {
	t.Helper()
	f := newHeldSnapshotFixtureOn(t, open, func(s *serverFixture) {
		s.placement.defaultPrefers, s.placement.hold, s.placement.liveness = []string{"name=preferred"}, hold, liveness
	}, teststore.WithClock(time.Now))
	engineHTTPRoot(t, newEngineFixture(f.server.store, EngineController{}), "a", "preferred", []capability.Grant{capability.NodesClaim})
	if err := f.server.store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "preferred", FreeSlots: new(1)}); err != nil {
		t.Fatal(err)
	}
	engineSQL(t, f.server.store, `INSERT INTO nodes(team,run_id,node_id,status,ready_at,spec_json,spec_hash,execution_json) VALUES ('a','run','build','pending',?,?,?,?)`, time.Now().UnixNano(), []byte(`{"id":"build"}`), "declaration", []byte(`{}`))
	snapshot, err := f.host.ReadSnapshot(t.Context(), "run")
	if err != nil || len(snapshot.Nodes) != 1 || store.OwnerCanExecute(f.owner)(snapshot.Nodes[0]) {
		t.Fatalf("job was not held for the preferred runner: %v", err)
	}
	return f, snapshot
}

func TestHeldOwnerSnapshotLetsTheOwnerRunWhenPlacementAllows(t *testing.T) {
	heldHeldOwnerSnapshotLetsTheOwnerRunWhenPlacementAllows(t, openEngineSQLite)
}

func heldHeldOwnerSnapshotLetsTheOwnerRunWhenPlacementAllows(t *testing.T, open storeOpener) {
	for _, test := range []struct {
		name             string
		hold, liveness   time.Duration
		change           func(*testing.T, heldSnapshotFixture)
		earliest, latest time.Duration
	}{
		// hack: the preference hold is a clock the held read computes, so it re-reads just after it.
		{"preference hold ends", 600 * time.Millisecond, time.Minute, nil, 600 * time.Millisecond, 601 * time.Millisecond},
		// hack: liveness and free slots have no clock or signal, so the placement re-check finds them.
		{"preferred runner ages out", time.Hour, 2 * time.Second, nil, 2 * time.Second, 3*time.Second + time.Millisecond},
		{"preferred runner has no free slot", time.Hour, time.Minute, func(t *testing.T, f heldSnapshotFixture) {
			if err := f.server.store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "preferred", FreeSlots: new(0)}); err != nil {
				t.Fatal(err)
			}
		}, 0, time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, snapshot := preferredRunnerFixtureOn(t, open, test.hold, test.liveness)
				answers := f.hold(t.Context(), localhostwire.SnapshotVersion(snapshot), 20*time.Second)
				synctest.Wait()
				if test.change != nil {
					test.change(t, f)
				}
				answer := <-answers
				if answer.err != nil || !answer.modified || !store.OwnerCanExecute(f.owner)(answer.snapshot.Nodes[0]) {
					t.Fatalf("owner may not run after %s: modified=%v err=%v", answer.waited, answer.modified, answer.err)
				}
				if answer.waited < test.earliest || answer.waited > test.latest {
					t.Fatalf("owner learned after %s, want between %s and %s", answer.waited, test.earliest, test.latest)
				}
			})
		})
	}
}

func TestHeldOwnerSnapshotEndsWhenTheOwnerLeaseLapses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil, teststore.WithClock(time.Now))
		after := f.version(t)
		// hack: an unsignalled lease end, as when the owner stops renewing, is found by its deadline.
		engineSQL(t, f.server.store, `UPDATE triggers SET lease_expires_at=? WHERE team='a' AND id='run'`, time.Now().Add(2*time.Second).UnixNano())
		answer := <-f.hold(t.Context(), after, 20*time.Second)
		var failure *apierr.Error
		if !errors.As(answer.err, &failure) || answer.waited != 2*time.Second+time.Millisecond {
			t.Fatalf("lapsed lease: waited=%s err=%v", answer.waited, answer.err)
		}
	})
}

func TestNextSnapshotReadUsesTheStoreClock(t *testing.T) {
	read := time.Unix(10_000, 0)
	for name, skew := range map[string]time.Duration{"store ahead": 10 * time.Minute, "store behind": -10 * time.Minute, "agreed": 0} {
		t.Run(name, func(t *testing.T) {
			storeNow := read.Add(skew)
			snapshot := store.RunSnapshot{StoreNow: storeNow, AuthorityUntil: storeNow.Add(3 * time.Second)}
			if next := nextSnapshotRead(snapshot, 0, read, read.Add(25*time.Second)); !next.Equal(read.Add(3*time.Second + time.Millisecond)) {
				t.Fatalf("authority deadline read at %s, want 3.001s after the read", next.Sub(read))
			}
		})
	}
}

func TestPlacementWaitingNamesReadyJobsTheOwnerMayNotRun(t *testing.T) {
	ready := time.Unix(10_000, 0)
	job := func(id string, settle func(*runstate.NodeRow)) runstate.NodeRow {
		row := runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: runspec.NodeID(id)}, Status: runstate.StatusPending, ReadyAt: &ready, OwnerExecution: &runstate.OwnerExecution{}}
		if settle != nil {
			settle(&row)
		}
		return row
	}
	nodes := []runstate.NodeRow{
		job("waiting", nil),
		job("allowed", func(n *runstate.NodeRow) { n.OwnerExecution.Allowed = true }),
		job("not ready", func(n *runstate.NodeRow) { n.ReadyAt = nil }),
		job("claimed", func(n *runstate.NodeRow) { n.ClaimedBy = "holder" }),
		job("cancelled", func(n *runstate.NodeRow) { n.CancelRequestedAt = &ready }),
		job("done", func(n *runstate.NodeRow) { n.Status = runstate.StatusDone }),
	}
	if waiting := placementWaiting(nodes); !slices.Equal(waiting, []runspec.NodeID{"waiting"}) {
		t.Fatalf("waiting on placement: %v", waiting)
	}
}

// The probe decides by the same placement rule as a full owner read, so the two agree on every job.
func TestPlacementProbeAgreesWithTheFullOwnerRead(t *testing.T) {
	heldPlacementProbeAgreesWithTheFullOwnerRead(t, openEngineSQLite)
}

func heldPlacementProbeAgreesWithTheFullOwnerRead(t *testing.T, open storeOpener) {
	for _, test := range []struct {
		name           string
		hold, liveness time.Duration
		change         func(*testing.T, heldSnapshotFixture)
		after          time.Duration
	}{
		{"held for a preferred runner", time.Hour, time.Minute, nil, 0},
		{"preference hold ended", 600 * time.Millisecond, time.Minute, nil, time.Second},
		{"preferred runner aged out", time.Hour, 2 * time.Second, nil, 3 * time.Second},
		{"preferred runner has no free slot", time.Hour, time.Minute, func(t *testing.T, f heldSnapshotFixture) {
			if err := f.server.store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "preferred", FreeSlots: new(0)}); err != nil {
				t.Fatal(err)
			}
		}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, _ := preferredRunnerFixtureOn(t, open, test.hold, test.liveness)
				if test.change != nil {
					test.change(t, f)
				}
				time.Sleep(test.after)
				assertPlacementProbeMatchesFullRead(t, f)
			})
		})
	}
}

func assertPlacementProbeMatchesFullRead(t *testing.T, f heldSnapshotFixture) {
	t.Helper()
	ctx := f.server.placementContext(t.Context())
	full, err := f.tenant.ReadOwnerSnapshot(ctx, f.owner.Authority, "run")
	if err != nil {
		t.Fatal(err)
	}
	jobs := []runspec.NodeID{}
	for _, node := range full.Nodes {
		jobs = append(jobs, node.Ref.NodeID)
	}
	probe, err := f.tenant.ProbeOwnerPlacement(ctx, f.owner.Authority, "run", jobs)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range full.Nodes {
		if probe.Allowed[node.Ref.NodeID] != node.OwnerExecution.Allowed {
			t.Fatalf("%s: probe allows %v, full read allows %v", node.Ref.NodeID, probe.Allowed[node.Ref.NodeID], node.OwnerExecution.Allowed)
		}
	}
}

// A rotation gives the old credential a future revocation and wakes every held read; the store
// test TestRotationWakesHeldReadsAndRevokesAtItsGrace drives a real rotation. Here the fixture's
// seeded runner root cannot be rotated, so its revocation is written directly and a committed
// revocation of another credential delivers the wake.
func TestHeldOwnerSnapshotEndsWhenARotatedAncestorIsRevoked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const grace = 3 * time.Second
		f := newHeldSnapshotFixture(t, nil, teststore.WithClock(time.Now))
		answers := f.hold(t.Context(), f.version(t), 20*time.Second)
		synctest.Wait()
		rotated := time.Now()
		revokes := rotated.Add(grace)
		engineSQL(t, f.server.store, `UPDATE capabilities SET revoked_at=?,authority_json=CAST(json_set(CAST(authority_json AS TEXT),'$.value.revoked_at',?) AS BLOB) WHERE prefix=?`, revokes.UnixNano(), revokes.UTC().Format(time.RFC3339Nano), f.owner.Capability.Parent.ID)
		_, other, err := teststore.ProvisionCredential(t.Context(), f.server.store, capability.ProvisionSpec{Kind: capability.ProvisionMember, Team: "a", Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "replaced"}, Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.TeamAdmin}})
		if err != nil {
			t.Fatal(err)
		}
		ref := capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: other.Prefix}
		if err := f.tenant.RevokeAuthority(t.Context(), runstate.Actor{Authority: ref}, ref); err != nil {
			t.Fatal(err)
		}
		// hack: the wake re-reads, finds the future revocation and waits again rather than answering.
		synctest.Wait()
		select {
		case answer := <-answers:
			t.Fatalf("hold answered at the wake: %v", answer.err)
		default:
		}
		answer := <-answers
		var failure *apierr.Error
		if !errors.As(answer.err, &failure) || time.Since(rotated) != grace+time.Millisecond {
			t.Fatalf("revoked ancestor ended the hold %s after rotation: %v", time.Since(rotated), answer.err)
		}
	})
}

// hack: a real listener with short timeouts, which a held read must extend.
func TestHeldOwnerSnapshotOutlivesTheListenerTimeouts(t *testing.T) {
	server, _, tenant, owner, bearer := localHostAwardFixture(t)
	listener := httptest.NewUnstartedServer(server.Handler())
	listener.Config.ReadTimeout, listener.Config.WriteTimeout = 100*time.Millisecond, 100*time.Millisecond
	listener.Start()
	t.Cleanup(listener.Close)
	f := newHeldSnapshotClient(t, heldSnapshotFixture{server: server, tenant: tenant, owner: owner, bearer: bearer, http: listener.Client(), url: listener.URL})
	after := f.version(t)
	answer := <-f.hold(t.Context(), after, 500*time.Millisecond)
	if answer.err != nil || answer.modified || answer.version != after {
		t.Fatalf("hold past listener timeouts: modified=%v err=%v", answer.modified, answer.err)
	}
}

func TestOwnerSnapshotCarriesItsVersion(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build")
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.url+"/api/v1/runs/run/local-host/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+f.bearer)
	response, err := f.http.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var snapshot runstate.RunSnapshot
	if err := json.NewDecoder(response.Body).Decode(&snapshot); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("ETag") != `W/"`+localhostwire.SnapshotVersion(snapshot)+`"` {
		t.Fatalf("unconditional read: HTTP %d ETag %q", response.StatusCode, response.Header.Get("ETag"))
	}
}

func TestRunWatchWakesOnlyForItsRunItsTeamAndRevocations(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	st := f.server.store
	same, sibling, foreign := st.WatchRun("a", "run"), st.WatchRun("a", "other"), st.WatchRun("b", "run")
	defer same.Release()
	defer sibling.Release()
	defer foreign.Release()
	closed := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	if _, err := st.AsOperator().RenewUnit(t.Context(), f.owner.Capability.Prefix, false); err != nil {
		t.Fatal(err)
	}
	if err := st.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "runner", Kinds: []capability.UnitKind{capability.UnitNode}, FreeSlots: new(1)}); err != nil {
		t.Fatal(err)
	}
	for name, ch := range map[string]<-chan struct{}{"run": same.Run, "team": same.Team, "authority": same.Authority} {
		if closed(ch) {
			t.Fatalf("lease renewal or runner poll woke the %s watch", name)
		}
	}
	f.acceptJobs(t, "build")
	if !closed(same.Run) || !closed(same.Team) || !closed(sibling.Team) || closed(sibling.Run) || closed(foreign.Run) || closed(foreign.Team) || closed(same.Authority) {
		t.Fatal("a run commit woke the wrong watches")
	}
	f.revokeOwner(t)
	if !closed(sibling.Authority) || !closed(foreign.Authority) {
		t.Fatal("revocation did not wake held reads")
	}
}

func TestNextPlacementChangeCoversEachClock(t *testing.T) {
	now := time.Unix(1000, 0)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	timeout := int64(3000)
	waiting := func() runstate.NodeRow {
		return runstate.NodeRow{Ref: runspec.NodeRef{RunID: "run", NodeID: "job"}, Status: runstate.StatusPending}
	}
	for _, test := range []struct {
		name string
		node func(*runstate.NodeRow)
		hold time.Duration
		want time.Duration
	}{
		{"ranking window ends", func(n *runstate.NodeRow) { n.ReadyAt = at(-time.Second) }, 0, limits.RankingWindow - time.Second},
		{"preference hold ends", func(n *runstate.NodeRow) { n.ReadyAt, n.QueueStartedAt = at(-time.Minute), at(-time.Second) }, 3 * time.Second, 2 * time.Second},
		{"group queue timeout lapses", func(n *runstate.NodeRow) {
			n.GroupWaitStartedAt = at(-time.Second)
			n.Execution.Concurrency = []runspec.Concurrency{{QueueTimeoutMS: &timeout}}
		}, 0, 2 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			node := waiting()
			test.node(&node)
			next, ok := nextPlacementChange([]runstate.NodeRow{node}, test.hold, now)
			if want := now.Add(test.want); !ok || !next.Equal(want) {
				t.Fatalf("next = %v %v, want %v", next, ok, want)
			}
		})
	}
	for name, settle := range map[string]func(*runstate.NodeRow){
		"claimed":   func(n *runstate.NodeRow) { n.ClaimedBy = "holder" },
		"cancelled": func(n *runstate.NodeRow) { n.CancelRequestedAt = at(-time.Second) },
		"done":      func(n *runstate.NodeRow) { n.Status = runstate.StatusDone },
		"allowed":   func(n *runstate.NodeRow) { n.OwnerExecution = &runstate.OwnerExecution{Allowed: true} },
		"past":      func(n *runstate.NodeRow) { n.ReadyAt = at(-time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			node := waiting()
			node.ReadyAt = at(time.Second)
			settle(&node)
			if next, ok := nextPlacementChange([]runstate.NodeRow{node}, time.Second, now); ok {
				t.Fatalf("settled job scheduled a re-read at %v", next)
			}
		})
	}
}

func (f heldSnapshotFixture) reads() int64 {
	return f.heldReads.Load()
}

// Each full read holds the store's only SQLite connection, so events a run writes while it
// dispatches, such as step reports, must not make its held read read again.
func TestHeldOwnerSnapshotIgnoresEventsTheOwnerDoesNotActOn(t *testing.T) {
	heldHeldOwnerSnapshotIgnoresEventsTheOwnerDoesNotActOn(t, openEngineSQLite)
}

func heldHeldOwnerSnapshotIgnoresEventsTheOwnerDoesNotActOn(t *testing.T, open storeOpener) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixtureOn(t, open, nil)
		f.acceptJobs(t, "build")
		answers := f.hold(t.Context(), f.version(t), 20*time.Second)
		synctest.Wait()
		before := f.reads()
		for i := range 200 {
			if err := f.tenant.AppendEvent(t.Context(), "run", "build", "log", []byte(fmt.Sprintf(`{"line":%d}`, i))); err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		synctest.Wait()
		if extra := f.reads() - before; extra != 0 {
			t.Fatalf("200 events caused %d full snapshot reads", extra)
		}
		select {
		case answer := <-answers:
			t.Fatalf("events answered the hold: modified=%v err=%v", answer.modified, answer.err)
		default:
		}
	})
}

func TestHeldReadWakesCoalesceABurstOfCommits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCommit, team := make(chan struct{}), make(chan struct{})
		read := time.Now()
		close(runCommit)
		wake, err := awaitSnapshotWake(t.Context(), runCommit, nil, team, nil, read, read.Add(25*time.Second))
		if err != nil || wake != wakeRead || time.Since(read) != snapshotReadPace {
			t.Fatalf("run commit woke a read %s after the last one: %v %v", time.Since(read), wake, err)
		}
		read = time.Now()
		close(team)
		wake, err = awaitSnapshotWake(t.Context(), nil, nil, team, nil, read, read.Add(25*time.Second))
		if err != nil || wake != wakePlacement || time.Since(read) != teamSnapshotPace {
			t.Fatalf("team commit woke a probe %s after the last read: %v %v", time.Since(read), wake, err)
		}
	})
}

func TestPostgresHeldOwnerSnapshot(t *testing.T) {
	const holdWait = 20 * time.Second
	const wakeBudget = 10 * time.Second
	t.Run("run commit wakes the hold", func(t *testing.T) {
		f := newHeldSnapshotFixtureOn(t, OpenPostgresTestStore, nil)
		after := f.version(t)
		answers := startPostgresSnapshotHold(t, f, after, holdWait, wakeBudget)
		f.acceptJobs(t, "build")
		answer := <-answers
		if answer.err != nil || !answer.modified || len(answer.snapshot.Nodes) != 1 || answer.version == after {
			t.Fatalf("commit hold: %+v", answer)
		}
	})
	t.Run("revocation ends the hold", func(t *testing.T) {
		f := newHeldSnapshotFixtureOn(t, OpenPostgresTestStore, nil)
		answers := startPostgresSnapshotHold(t, f, f.version(t), holdWait, wakeBudget)
		f.revokeOwner(t)
		var failure *apierr.Error
		if answer := <-answers; !errors.As(answer.err, &failure) || failure.Code != hosterr.Unauthenticated && failure.Code != hosterr.Forbidden {
			t.Fatalf("revoked owner hold: %+v", answer)
		}
		if held := f.held(); held != 0 {
			t.Fatalf("%d holds remain", held)
		}
	})
	t.Run("placement changes wake the hold", func(t *testing.T) {
		f, snapshot := preferredRunnerFixtureOn(t, OpenPostgresTestStore, time.Hour, time.Minute)
		assertPlacementProbeMatchesFullRead(t, f)
		answers := startPostgresSnapshotHold(t, f, localhostwire.SnapshotVersion(snapshot), holdWait, wakeBudget)
		if err := f.server.store.AsOperator().RecordRunnerPoll(t.Context(), store.UnitDemand{CapabilityPrefix: "preferred", FreeSlots: new(0)}); err != nil {
			t.Fatal(err)
		}
		answer := <-answers
		if answer.err != nil || !answer.modified || len(answer.snapshot.Nodes) != 1 || !store.OwnerCanExecute(f.owner)(answer.snapshot.Nodes[0]) {
			t.Fatalf("placement hold: %+v", answer)
		}
		assertPlacementProbeMatchesFullRead(t, f)
	})
	t.Run("log events leave the hold unchanged", func(t *testing.T) {
		f := newHeldSnapshotFixtureOn(t, OpenPostgresTestStore, nil)
		f.acceptJobs(t, "build")
		const holdWait = 4 * time.Second
		answers := startPostgresSnapshotHold(t, f, f.version(t), holdWait, holdWait+10*time.Second)
		if err := f.tenant.AppendEvent(t.Context(), "run", "build", "log", []byte(`{"line":1}`)); err != nil {
			t.Fatal(err)
		}
		if f.held() != 1 {
			t.Fatal("hold expired before the log event committed")
		}
		if answer := <-answers; answer.err != nil || answer.modified || answer.waited < holdWait {
			t.Fatalf("log event answered the hold: %+v", answer)
		}
		if reads := f.reads(); reads != 2 {
			t.Fatalf("full snapshot reads = %d, want the initial read and the timeout read", reads)
		}
	})
}

// safety: start the change after the armed request reads the unchanged snapshot.
func startPostgresSnapshotHold(t *testing.T, f heldSnapshotFixture, after string, wait, deadline time.Duration) <-chan heldAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	t.Cleanup(cancel)
	answers := f.hold(ctx, after, wait)
	select {
	case <-f.firstWait:
	case answer := <-answers:
		t.Fatalf("hold answered before waiting on the unchanged snapshot: %+v", answer)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return answers
}
