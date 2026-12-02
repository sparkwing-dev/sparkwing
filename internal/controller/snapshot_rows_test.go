package controller

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

func TestOwnerRowsReconstructConcurrentHeldReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldSnapshotFixture(t, nil)
		jobs := make([]string, 36)
		for i := range jobs {
			jobs[i] = fmt.Sprintf("job-%d", i)
		}
		f.acceptJobs(t, jobs...)
		snapshot, err := f.host.ReadOwnerRows(t.Context(), "run")
		if err != nil || snapshot.OwnerRows.Version == "" || len(snapshot.Nodes) != len(jobs) {
			t.Fatalf("initial full read: %v, %d rows, version %q", err, len(snapshot.Nodes), snapshot.OwnerRows.Version)
		}
		order := rand.New(rand.NewPCG(216, 593)).Perm(len(jobs))
		for i := 0; i < len(order); {
			base := snapshot.OwnerRows.Version
			result := make(chan heldAnswer, 1)
			read := func() {
				got, version, changed, err := f.host.WaitOwnerRows(t.Context(), "run", base, 10*time.Second)
				result <- heldAnswer{snapshot: got, version: version, modified: changed, err: err}
			}
			width := min(2+i%4, len(order)-i)
			racesRead := i%2 == 0
			if racesRead {
				width = 1
				go read()
				synctest.Wait()
				select {
				case <-f.firstWait:
				default:
					t.Fatal("the held row read was not observed waiting")
				}
			}
			for _, index := range order[i : i+width] {
				f.ready(t, jobs[index])
			}
			if !racesRead {
				read()
			}
			i += width
			update := <-result
			if update.err != nil || !update.modified || update.snapshot.OwnerRows.Base != base || len(update.snapshot.Nodes) != width {
				t.Fatalf("held update %d rows, want %d at %s: %+v", len(update.snapshot.Nodes), width, base, update.err)
			}
			if err := snapshot.ApplyOwnerRows(update.snapshot); err != nil {
				t.Fatal(err)
			}
			var full runstate.RunSnapshot
			if err := f.host.RefreshOwnerRows(t.Context(), "run", &full); err != nil {
				t.Fatal(err)
			}
			if snapshot.OwnerRows.Version != full.OwnerRows.Version || !reflect.DeepEqual(snapshot.Nodes, full.Nodes) || !reflect.DeepEqual(snapshot.Run, full.Run) || !reflect.DeepEqual(snapshot.Expansions, full.Expansions) {
				t.Fatalf("reconstructed view diverged after %d changes", i)
			}
		}
		_, version, changed, err := f.host.WaitOwnerRows(t.Context(), "run", snapshot.OwnerRows.Version, 10*time.Millisecond)
		if err != nil || changed || version != snapshot.OwnerRows.Version {
			t.Fatalf("unchanged row cursor: changed=%t version=%q err=%v", changed, version, err)
		}
	})
}

func TestOwnerRowsReconstructStoredBoundaries(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build", "untouched")
	snapshot, err := f.host.ReadOwnerRows(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	body := json.RawMessage(`{"jobs":[]}`)
	registration, err := runspec.BuildSecretRegistration(runspec.Request{}, runspec.Resolved{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(registration)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := runspec.CanonicalHash(struct {
		Body         json.RawMessage
		Registration runspec.SecretRegistration
	}{body, registration})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name, update string
		args         []any
	}{
		{"debug pause", `status_detail='paused'`, nil},
		{"debug resume", `status_detail=''`, nil},
		{"approval pending", `status='approval_pending'`, nil},
		{"approval resolved", `status='pending'`, nil},
		{"expansion expected", `status='done',outcome='success',finished_at=1,expansion='expected'`, nil},
		{"empty expansion accepted", `expansion='accepted',expansion_body=?,expansion_digest=?,expansion_registration=?`, []any{[]byte(body), string(digest), encoded}},
	} {
		t.Run(step.name, func(t *testing.T) {
			engineSQL(t, f.server.store, "UPDATE nodes SET "+step.update+" WHERE team='a' AND run_id='run' AND node_id='build'", step.args...)
			update, _, modified, err := f.host.WaitOwnerRows(t.Context(), "run", snapshot.OwnerRows.Version, time.Millisecond)
			if err != nil || !modified || update.OwnerRows.Base != snapshot.OwnerRows.Version ||
				len(update.Nodes) != 1 || update.Nodes[0].Ref.NodeID != "build" {
				t.Fatalf("boundary update: modified=%t rows=%d err=%v", modified, len(update.Nodes), err)
			}
			if err := snapshot.ApplyOwnerRows(update); err != nil {
				t.Fatal(err)
			}
			var full runstate.RunSnapshot
			if err := f.host.RefreshOwnerRows(t.Context(), "run", &full); err != nil {
				t.Fatal(err)
			}
			if snapshot.OwnerRows.Version != full.OwnerRows.Version || !reflect.DeepEqual(snapshot.Nodes, full.Nodes) ||
				!reflect.DeepEqual(snapshot.Run, full.Run) || !reflect.DeepEqual(snapshot.Expansions, full.Expansions) {
				t.Fatal("reconstructed boundary differed from a fresh full snapshot")
			}
		})
	}
	if len(snapshot.Expansions) != 1 {
		t.Fatal("accepted empty expansion was lost")
	}
}

func TestOwnerRowsPlacementOnlyReturnsAFullSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, _ := preferredRunnerFixture(t, 600*time.Millisecond, time.Minute)
		snapshot, err := f.host.ReadOwnerRows(t.Context(), "run")
		if err != nil || len(snapshot.Nodes) != 1 || snapshot.Nodes[0].OwnerExecution.Allowed {
			t.Fatalf("initial job was not held for placement: %v", err)
		}
		update, version, changed, err := f.host.WaitOwnerRows(t.Context(), "run", snapshot.OwnerRows.Version, 5*time.Second)
		if err != nil || !changed || version == snapshot.OwnerRows.Version || update.OwnerRows.Base != "" ||
			len(update.Nodes) != 1 || !update.Nodes[0].OwnerExecution.Allowed {
			t.Fatalf("placement-only change did not return a full eligible projection: changed=%t rows=%d err=%v", changed, len(update.Nodes), err)
		}
	})
}

func TestOwnerRowsResyncAndOldOwner(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build", "test")
	read := func() runstate.RunSnapshot {
		t.Helper()
		got, err := f.host.ReadOwnerRows(t.Context(), "run")
		if err != nil || len(got.Nodes) != 2 || got.OwnerRows.Base != "" {
			t.Fatalf("full read: rows=%d err=%v", len(got.Nodes), err)
		}
		return got
	}
	expectFull := func(base string) {
		t.Helper()
		got, _, changed, err := f.host.WaitOwnerRows(t.Context(), "run", base, time.Millisecond)
		if err != nil || !changed || len(got.Nodes) != 2 || got.OwnerRows.Base != "" {
			t.Fatalf("resync: rows=%d changed=%t err=%v", len(got.Nodes), changed, err)
		}
	}
	initial := read()
	engineSQL(t, f.server.store, `UPDATE run_revisions SET revision=revision+1 WHERE team='a' AND run_id='run'`)
	expectFull(initial.OwnerRows.Version)
	initial = read()
	engineSQL(t, f.server.store, `UPDATE run_revisions SET revision=revision+4097 WHERE team='a' AND run_id='run'`)
	expectFull(initial.OwnerRows.Version)
	initial = read()
	engineSQL(t, f.server.store, `UPDATE runs SET plan_hash='amended' WHERE team='a' AND id='run'`)
	expectFull(initial.OwnerRows.Version)
	initial = read()
	engineSQL(t, f.server.store, `UPDATE nodes SET seq=seq+1 WHERE team='a' AND run_id='run' AND node_id='build'`)
	expectFull(initial.OwnerRows.Version)
	initial = read()
	engineSQL(t, f.server.store, `UPDATE run_revisions SET epoch='different-history' WHERE team='a' AND run_id='run'`)
	expectFull(initial.OwnerRows.Version)
	f = newHeldSnapshotClient(t, f)
	initial = read()
	legacy, err := f.host.ReadSnapshot(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	f.ready(t, "build")
	old, _, changed, err := f.host.WaitSnapshot(t.Context(), "run", localhostwire.SnapshotVersion(legacy), time.Millisecond)
	if err != nil || !changed || len(old.Nodes) != 2 || old.OwnerRows.Version != "" {
		t.Fatalf("old owner: changed=%t rows=%d err=%v", changed, len(old.Nodes), err)
	}
	inner := f.http.Transport
	f.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.Header.Del(localhostwire.RowsHeldHeader)
		return inner.RoundTrip(r)
	})}
	f = newHeldSnapshotClient(t, f)
	expectFull(initial.OwnerRows.Version)
	if got := read(); got.OwnerRows.Version != "" {
		t.Fatalf("old controller issued a row cursor: %q", got.OwnerRows.Version)
	}
}

func TestOwnerRowsTrackClaimStartAndSettlementWithoutRenewal(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build", "untouched")
	snapshot, err := f.host.ReadOwnerRows(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, changed bool) {
		t.Helper()
		update, _, modified, err := f.host.WaitOwnerRows(t.Context(), "run", snapshot.OwnerRows.Version, time.Millisecond)
		if err != nil || modified != changed {
			t.Fatalf("%s: modified=%t want %t: %v", name, modified, changed, err)
		}
		if changed {
			if len(update.Nodes) != 1 || update.Nodes[0].Ref.NodeID != "build" {
				t.Fatalf("%s: unexpected replacement job rows %+v", name, update.Nodes)
			}
			if err := snapshot.ApplyOwnerRows(update); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.ready(t, "build")
	check("release", true)
	ref := runspec.NodeRef{RunID: "run", NodeID: "build"}
	owner := engineActor(capability.Authorized{Principal: f.owner, Binding: f.owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}})
	claim, err := f.tenant.ReconcileNode(t.Context(), store.ReconcileRequest{Ref: ref, Actor: owner, Policy: runstate.SourceNone})
	if err != nil || claim.Kind != runstate.Execute {
		t.Fatalf("claim: %s %v", claim.Kind, err)
	}
	check("claim", true)
	principal, err := f.server.store.AsOperator().LookupCapability(t.Context(), sha256.Sum256(claim.Bearer))
	if err != nil {
		t.Fatal(err)
	}
	holder := engineActor(capability.Authorized{Principal: principal, Binding: principal.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run", NodeID: "build"}})
	binding := runstate.CapacityBinding{RunID: "run", NodeID: "build", Generation: int64(claim.Node.Generation)}
	if grant, err := f.tenant.MayStart(t.Context(), binding, holder); err != nil || grant.Kind != runstate.AcquireGranted {
		t.Fatalf("permit: %s %v", grant.Kind, err)
	}
	started, err := f.tenant.TransitionNode(t.Context(), store.StartNode{Ref: ref, Actor: holder, SourceAttempt: new(runspec.AttemptOrdinal(0))})
	if err != nil {
		t.Fatal(err)
	}
	check("start", true)
	if _, err := f.tenant.RenewNodeClaim(t.Context(), ref, holder); err != nil {
		t.Fatal(err)
	}
	check("renewal", false)
	if _, err := f.tenant.TransitionNode(t.Context(), store.ReportNode{Ref: ref, Actor: holder, SourceAttempt: &started.Attempt, Outcome: runstate.NodeSuccess, Result: &runstate.NodeResult{Outcome: runstate.NodeSuccess}}); err != nil {
		t.Fatal(err)
	}
	check("settlement", true)
}

func TestOwnerRowsDropsInvalidCursorAndKeepsItsBaselinePrivate(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build", "test")
	inner := f.http.Transport
	var cursors []string
	var corrupted bool
	f.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		cursors = append(cursors, r.Header.Get(localhostwire.RowsHeldHeader))
		resp, err := inner.RoundTrip(r)
		if err == nil && !corrupted && resp.Header.Get(localhostwire.RowsBaseHeader) != "" {
			resp.Header.Set(localhostwire.RowsBaseHeader, "invalid-base")
			corrupted = true
		}
		return resp, err
	})}
	f = newHeldSnapshotClient(t, f)
	initial, err := f.host.ReadOwnerRows(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	initial.Nodes[0].OwnerExecution.Allowed = true
	initial.Nodes[0].StatusDetail = "caller changed"
	f.ready(t, "build")
	current, err := f.host.ReadOwnerRows(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"1", initial.OwnerRows.Version, "1"}; !reflect.DeepEqual(cursors, want) || !corrupted {
		t.Fatalf("expected delta refusal and a full refresh, sent cursors %q", cursors)
	}
	if len(current.Nodes) != 2 || current.Nodes[0].ReadyAt == nil {
		t.Fatalf("full refresh missing ready job: nodes=%d", len(current.Nodes))
	}
	current.Nodes[0].StatusDetail = "caller changed again"
	unchanged, err := f.host.ReadOwnerRows(t.Context(), "run")
	if err != nil || unchanged.Nodes[0].StatusDetail != "" {
		t.Fatalf("caller's mutation reached the held baseline: %v", err)
	}
}

func TestOwnerRowsResyncsAcrossStoreInstances(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build", "test")
	initial, err := f.host.ReadOwnerRows(t.Context(), "run")
	if err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, file string
	db := teststore.SQL(t, f.server.store)
	if err := db.QueryRowContext(t.Context(), `PRAGMA database_list`).Scan(&seq, &name, &file); err != nil || file == "" {
		t.Fatalf("fixture database path unavailable: %v", err)
	}
	reopened, err := teststore.OpenExisting(t, file)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	tenant, err := reopened.ForTeam(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	result, err := tenant.ReadOwnerSnapshotRows(t.Context(), f.owner.Authority, "run", initial.OwnerRows.Version, "", false)
	if err != nil || result.Delta || result.Version == initial.OwnerRows.Version || len(result.Snapshot.Nodes) != 2 {
		t.Fatalf("reopened store did not resync: delta=%t rows=%d err=%v", result.Delta, len(result.Snapshot.Nodes), err)
	}
}

func TestOwnerRowsFinishedRunDiscardsRevisionsAndReadsFull(t *testing.T) {
	f := newHeldSnapshotFixture(t, nil)
	f.acceptJobs(t, "build")
	initial, err := f.host.ReadOwnerRows(t.Context(), "run")
	if err != nil || initial.OwnerRows.Version == "" {
		t.Fatalf("active run did not issue a cursor: %v", err)
	}
	engineSQL(t, f.server.store, `UPDATE nodes SET status='done',outcome='success',finished_at=1 WHERE team='a' AND run_id='run'`)
	db := teststore.SQL(t, f.server.store)
	assertRevisions := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRowContext(t.Context(), `SELECT
			(SELECT COUNT(*) FROM run_revisions WHERE team='a' AND run_id='run') +
			(SELECT COUNT(*) FROM node_revisions WHERE team='a' AND run_id='run')`).Scan(&n); err != nil || n != want {
			t.Fatalf("revision rows=%d, want %d: %v", n, want, err)
		}
	}
	assertRevisions(2)
	actor := engineActor(capability.Authorized{Principal: f.owner, Binding: f.owner.Capability.Binding, Target: capability.Target{Team: "a", RunID: "run"}})
	if _, err := f.tenant.TransitionRun(t.Context(), runstate.RunTransition{RunID: "run", Actor: actor, Cause: runstate.RunFinish}); err != nil {
		t.Fatal(err)
	}
	assertRevisions(0)
	engineSQL(t, f.server.store, `UPDATE nodes SET status_detail='late diagnostic' WHERE team='a' AND run_id='run'`)
	assertRevisions(0)
	finished, err := f.tenant.ReadOwnerSnapshotRows(t.Context(), f.owner.Authority, "run", initial.OwnerRows.Version, "", false)
	if err != nil || finished.Delta || finished.Version != "" || len(finished.Snapshot.Nodes) != 1 ||
		finished.Snapshot.Nodes[0].StatusDetail != "late diagnostic" {
		t.Fatalf("finished read: delta=%t version=%q rows=%d err=%v", finished.Delta, finished.Version, len(finished.Snapshot.Nodes), err)
	}
}
