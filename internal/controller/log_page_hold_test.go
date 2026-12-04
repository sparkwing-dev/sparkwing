package controller

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/blob"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/egress"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/internal/store/teststore"
)

type heldLogFixture struct {
	server *Server
	state  *store.Store
	peer   capability.Subject
}

func newHeldLogFixture(t *testing.T) heldLogFixture {
	t.Helper()
	return newHeldLogFixtureWithClock(t, time.Now)
}

func newHeldLogFixtureWithClock(t *testing.T, clock func() time.Time) heldLogFixture {
	t.Helper()
	st := openEngineSQLite(t, teststore.WithClock(clock))
	var run store.Run
	run.ID, run.Pipeline, run.Status = outcomeFixtureRun, "fixture", "running"
	if err := teststore.SeedRun(st, t.Context(), store.DefaultTeam, run); err != nil {
		t.Fatal(err)
	}
	peer := capability.Subject{Kind: capability.SubjectLocal, ID: "local:fixture"}
	return heldLogFixture{server: New(st, nil).WithPeerIdentity(func(*http.Request) capability.Subject { return peer }), state: st, peer: peer}
}

func (f heldLogFixture) request(t *testing.T, cursor string, wait bool) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return f.requestContext(t.Context(), cursor, wait)
}

func (f heldLogFixture) requestContext(ctx context.Context, cursor string, wait bool) <-chan *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/runs/"+outcomeFixtureRun+"/logs?cursor="+url.QueryEscape(cursor), nil)
	req.Header.Set("Accept", "application/json")
	if wait {
		req.Header.Set(localhostwire.LogWaitHeader, "5000")
	}
	handler := f.server.Handler()
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		answers <- reply
	}()
	return answers
}

func readHeldLogPage(t *testing.T, reply *httptest.ResponseRecorder) controllerwire.LogPage {
	t.Helper()
	var page controllerwire.LogPage
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &page) != nil || page.NextCursor == "" {
		t.Fatalf("log page = %d %s", reply.Code, reply.Body)
	}
	return page
}

func (f heldLogFixture) hold(t *testing.T, cursor string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return f.holdContext(t, t.Context(), cursor)
}

func (f heldLogFixture) holdContext(t *testing.T, ctx context.Context, cursor string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	answers := f.requestContext(ctx, cursor, true)
	synctest.Wait()
	select {
	case reply := <-answers:
		t.Fatalf("controller answered before waiting: %d %s", reply.Code, reply.Body)
	default:
	}
	return answers
}

func TestHeldLogPageRefusesRevokedPeerImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		ctx := t.Context()
		_, admin, err := teststore.ProvisionCredential(ctx, f.state, capability.ProvisionSpec{
			Kind: capability.ProvisionMember, Team: string(store.DefaultTeam),
			Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "revoker"},
			Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.TeamAdmin},
		})
		if err != nil {
			t.Fatal(err)
		}
		page := readHeldLogPage(t, <-f.request(t, "", false))
		auth, err := f.state.AsOperator().ReadAuthentication(ctx, capability.CredentialLookup{Class: capability.CredentialPeer, Peer: f.peer}, capability.RequestEvidence{})
		if err != nil || len(auth.Authorities) != 1 {
			t.Fatalf("resolve peer: %v", err)
		}
		tenant, err := f.state.ForTeam(ctx, store.DefaultTeam)
		if err != nil {
			t.Fatal(err)
		}
		answers := f.hold(t, page.NextCursor)
		start := time.Now()
		actor := runstate.Actor{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: admin.Prefix}}
		if err := tenant.RevokeAuthority(ctx, actor, auth.Authorities[0].Principal.Authority); err != nil {
			t.Fatal(err)
		}
		reply := <-answers
		if reply.Code != http.StatusUnauthorized || time.Since(start) != 0 {
			t.Fatalf("revoked log wait answered %d after %v: %s", reply.Code, time.Since(start), reply.Body)
		}
	})
}

func TestHeldLogPageAnswersAtCredentialExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		page := readHeldLogPage(t, <-f.request(t, "", false))
		expiry := time.Now().Add(2 * time.Second)
		engineSQL(t, f.state, `UPDATE capabilities SET expires_at=?,authority_json=CAST(json_set(authority_json,'$.value.expires_at',?) AS BLOB) WHERE team=? AND subject_kind='local' AND subject_id=?`,
			expiry.UnixNano(), expiry.Format(time.RFC3339Nano), store.DefaultTeam, f.peer.ID)
		reply := <-f.hold(t, page.NextCursor)
		if reply.Code != http.StatusUnauthorized || !time.Now().Equal(expiry) {
			t.Fatalf("expiry answered %d at %v, want 401 at %v: %s", reply.Code, time.Now(), expiry, reply.Body)
		}
	})
}

func TestHeldLogPageAnswersImmediatelyOnShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		page := readHeldLogPage(t, <-f.request(t, "", false))
		answers := f.hold(t, page.NextCursor)
		start := time.Now()
		f.server.snapshotHolds.close()
		reply := <-answers
		if reply.Code != http.StatusServiceUnavailable || time.Since(start) != 0 {
			t.Fatalf("shutdown answered %d after %v: %s", reply.Code, time.Since(start), reply.Body)
		}
	})
}

func TestHeldLogPageReleasesScanPermitAndCallerCancellationEndsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		f.server.WithEgressMeter(egress.New(egress.Config{MaxDownloadsPerPrincipal: 1}))
		page := readHeldLogPage(t, <-f.request(t, "", false))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		answers := f.requestContext(ctx, page.NextCursor, true)
		synctest.Wait()
		select {
		case reply := <-answers:
			t.Fatalf("log read returned before cancellation: %d %s", reply.Code, reply.Body)
		default:
		}
		readHeldLogPage(t, <-f.request(t, page.NextCursor, false))
		before := time.Now()
		cancel()
		<-answers
		f.server.snapshotHolds.mu.Lock()
		holds := f.server.snapshotHolds.held
		f.server.snapshotHolds.mu.Unlock()
		if holds != 0 || time.Since(before) != 0 {
			t.Fatalf("cancellation left %d holds after %s", holds, time.Since(before))
		}
	})
}

func TestHeldLogPageWakesOnCancelledRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		before := readHeldLogPage(t, <-f.request(t, "", false))
		answers := f.hold(t, before.NextCursor)
		start := time.Now()
		if err := teststore.SeedRunFinish(f.state, t.Context(), store.DefaultTeam, outcomeFixtureRun, "cancelled", ""); err != nil {
			t.Fatal(err)
		}
		tenant, err := f.state.ForTeam(t.Context(), store.DefaultTeam)
		if err != nil {
			t.Fatal(err)
		}
		if err := tenant.AppendEvent(t.Context(), outcomeFixtureRun, "", "note", []byte("{}")); err != nil {
			t.Fatal(err)
		}
		reply := <-answers
		page := readHeldLogPage(t, reply)
		if !page.Complete || reply.Header().Get(localhostwire.LogHeldHeader) != "1" || time.Since(start) != 0 {
			t.Fatalf("cancelled log page = %+v after %v", page, time.Since(start))
		}
	})
}

func TestHeldLogPageWakesAtWriterAbandonment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		seedHeldFixtureStream(t, f, false)
		deadline := time.Now().Add(2 * time.Second)
		engineSQL(t, f.state, `INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,needs_labels,prefers_labels,generation,lease_expires_at,claimed_by,capability_prefix,claimed_at)
			VALUES (?,?,'claimed','trigger',1,1,?,?,1,?,'fixture','fixture-prefix',1)`, store.DefaultTeam, outcomeFixtureRun, []byte(`[]`), []byte(`[]`), deadline.UnixNano())
		first := readHeldLogPage(t, <-f.request(t, "", false))
		reply := <-f.hold(t, first.NextCursor)
		page := readHeldLogPage(t, reply)
		if reply.Header().Get(localhostwire.LogHeldHeader) != "1" || len(page.Incomplete) != 1 || page.Incomplete[0].Reason != "writer_lost" || !time.Now().Equal(deadline) {
			t.Fatalf("abandonment page = %+v at %v, want writer_lost at %v", page, time.Now(), deadline)
		}
	})
}

func TestHeldLogPageRescansWhenWriterDeadlineLapsesBeforeDeadlineQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		clockNow := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		var reads, advanceOn int
		var advanceTo time.Time
		f := newHeldLogFixtureWithClock(t, func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			reads++
			if advanceOn > 0 && reads == advanceOn {
				clockNow = advanceTo
			}
			return clockNow
		})
		seedHeldFixtureStream(t, f, false)
		deadline := teststore.Now(f.state).Add(2 * time.Second)
		engineSQL(t, f.state, `INSERT INTO triggers(team,id,status,unit_kind,available_at,created_at,needs_labels,prefers_labels,generation,lease_expires_at,claimed_by,capability_prefix,claimed_at)
			VALUES (?,?,'claimed','trigger',1,1,?,?,1,?,'fixture','fixture-prefix',1)`, store.DefaultTeam, outcomeFixtureRun, []byte(`[]`), []byte(`[]`), deadline.UnixNano())
		first := readHeldLogPage(t, <-f.request(t, "", false))

		mu.Lock()
		reads = 0
		mu.Unlock()
		probeCtx, cancelProbe := context.WithCancel(t.Context())
		probe := f.requestContext(probeCtx, first.NextCursor, true)
		synctest.Wait()
		select {
		case reply := <-probe:
			t.Fatalf("calibration read did not wait: %d %s", reply.Code, reply.Body)
		default:
		}
		mu.Lock()
		deadlineRead := reads
		mu.Unlock()
		cancelProbe()
		<-probe

		mu.Lock()
		reads = 0
		advanceOn = deadlineRead
		advanceTo = deadline
		mu.Unlock()
		start := time.Now()
		reply := <-f.request(t, first.NextCursor, true)
		page := readHeldLogPage(t, reply)
		if reply.Header().Get(localhostwire.LogHeldHeader) != "" || len(page.Incomplete) != 1 || page.Incomplete[0].Reason != "writer_lost" || time.Since(start) != 0 {
			t.Fatalf("raced writer deadline page = %+v (held=%q) after %v, want immediate writer_lost without hold", page, reply.Header().Get(localhostwire.LogHeldHeader), time.Since(start))
		}
	})
}

type logArmBarrier struct {
	*store.Store
	once    sync.Once
	armed   chan struct{}
	proceed chan struct{}
}

func (w *logArmBarrier) WatchLogs(team store.Team, run string) store.RunWatch {
	watch := w.Store.WatchLogs(team, run)
	w.once.Do(func() {
		close(w.armed)
		<-w.proceed
	})
	return watch
}

func TestHeldLogPageReadsCommitBetweenWatchAndScanAndResumesInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		objects, subject, stream := seedHeldFixtureStream(t, f, true)
		first := readHeldLogPage(t, <-f.request(t, "", false))

		barrier := &logArmBarrier{Store: f.state, armed: make(chan struct{}), proceed: make(chan struct{})}
		f.server.runWake = barrier
		answers := f.request(t, first.NextCursor, true)
		select {
		case <-barrier.armed:
		case reply := <-answers:
			t.Fatalf("read answered without arming a watch: %d %s", reply.Code, reply.Body)
		}
		start := time.Now()
		appendHeldFixtureSegment(t, f.state, objects, subject, stream, 1, 0, "first\n")
		close(barrier.proceed)
		second := readHeldLogPage(t, <-answers)
		if len(second.Records) != 1 || second.Records[0].Line != "first" || time.Since(start) != 0 {
			t.Fatalf("raced segment gave %+v after %v", second, time.Since(start))
		}
		appendHeldFixtureSegment(t, f.state, objects, subject, stream, 2, 6, "second\nthird\n")
		reconnected := readHeldLogPage(t, <-f.request(t, second.NextCursor, true))
		polled := readHeldLogPage(t, <-f.request(t, first.NextCursor, false))
		if got := append(second.Records, reconnected.Records...); !reflect.DeepEqual(got, polled.Records) || len(got) != 3 {
			t.Fatalf("resumed records = %+v, polling = %+v", got, polled.Records)
		}
	})
}

func seedHeldFixtureStream(t *testing.T, f heldLogFixture, sealed bool) (*blob.Filesystem, blob.LogSubject, string) {
	t.Helper()
	objects, err := blob.NewFilesystem(blob.FilesystemOptions{Directory: t.TempDir(), Endpoint: "https://controller.invalid", SigningKey: bytes.Repeat([]byte{41}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := objects.Close(); err != nil {
			t.Error(err)
		}
	})
	f.server.WithDataObjects(objects)
	subject := blob.LogSubject{Kind: blob.LogOwnerUnit, Team: string(store.DefaultTeam), RunID: outcomeFixtureRun, Unit: &blob.LogUnit{Kind: blob.LogTrigger, Generation: 1}}
	raw, err := json.Marshal(subject)
	if err != nil {
		t.Fatal(err)
	}
	stream := fmt.Sprintf("%x", sha256.Sum256(raw))
	var seal any
	completeness := "open"
	if sealed {
		seal, completeness = 1, "complete"
	}
	engineSQL(t, f.state, `INSERT INTO log_streams(team,run_id,id,subject_kind,generation,unit_kind,prefix,retention_class,sealed_at,completeness,created_at,updated_at)
		VALUES (?,?,?,'owner_unit',1,'trigger','logs/fixture','r30',?,?,1,1)`, subject.Team, subject.RunID, stream, seal, completeness)
	return objects, subject, stream
}

type revokeOnFirstHeldObject struct {
	*blob.Filesystem
	opens  int
	revoke func(context.Context) error
}

func (o *revokeOnFirstHeldObject) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	o.opens++
	rc, err := o.Filesystem.Get(ctx, key)
	if err == nil && o.opens == 1 {
		if err := o.revoke(ctx); err != nil {
			_ = rc.Close()
			return nil, err
		}
	}
	return rc, err
}

func TestHeldLogPageRefusesRevocationBetweenSegmentsAfterWaking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		objects, subject, stream := seedHeldFixtureStream(t, f, true)
		ctx := t.Context()
		_, admin, err := teststore.ProvisionCredential(ctx, f.state, capability.ProvisionSpec{
			Kind: capability.ProvisionMember, Team: string(store.DefaultTeam),
			Subject: capability.Subject{Kind: capability.SubjectAccount, ID: "revoker"},
			Binding: capability.Binding{Kind: capability.BindingNone}, Grants: []capability.Grant{capability.TeamAdmin},
		})
		if err != nil {
			t.Fatal(err)
		}
		tenant, err := f.state.ForTeam(ctx, store.DefaultTeam)
		if err != nil {
			t.Fatal(err)
		}
		first := readHeldLogPage(t, <-f.request(t, "", false))
		auth, err := f.state.AsOperator().ReadAuthentication(ctx, capability.CredentialLookup{Class: capability.CredentialPeer, Peer: f.peer}, capability.RequestEvidence{})
		if err != nil || len(auth.Authorities) != 1 {
			t.Fatalf("resolve peer: %v", err)
		}
		revoke := &revokeOnFirstHeldObject{Filesystem: objects, revoke: func(ctx context.Context) error {
			actor := runstate.Actor{Authority: capability.AuthorityRef{Kind: capability.AuthorityCapability, ID: admin.Prefix}}
			return tenant.RevokeAuthority(ctx, actor, auth.Authorities[0].Principal.Authority)
		}}
		f.server.WithDataObjects(revoke)
		answers := f.hold(t, first.NextCursor)
		appendHeldFixtureSegment(t, f.state, objects, subject, stream, 1, 0, "first\n")
		appendHeldFixtureSegment(t, f.state, objects, subject, stream, 2, 6, "second\n")
		start := time.Now()
		if err := tenant.AppendEvent(ctx, outcomeFixtureRun, "", "note", []byte("{}")); err != nil {
			t.Fatal(err)
		}
		reply := <-answers
		if reply.Code != http.StatusUnauthorized || revoke.opens != 1 || time.Since(start) != 0 {
			t.Fatalf("revoked log scan = %d with %d objects opened after %v: %s", reply.Code, revoke.opens, time.Since(start), reply.Body)
		}
	})
}

func appendHeldFixtureSegment(t *testing.T, st *store.Store, objects *blob.Filesystem, subject blob.LogSubject, stream string, index, offset int64, lines string) {
	t.Helper()
	var encoded bytes.Buffer
	gzipWriter := gzip.NewWriter(&encoded)
	if _, err := gzipWriter.Write([]byte(lines)); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	name, err := blob.LogObjectKey(subject, "r30", index)
	if err != nil {
		t.Fatal(err)
	}
	digest := blob.Digest(fmt.Sprintf("%x", sha256.Sum256(encoded.Bytes())))
	signed, _, err := objects.SignLogPut(t.Context(), name, int64(encoded.Len()), digest, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	reply := httptest.NewRecorder()
	objects.ServeHTTP(reply, httptest.NewRequest(http.MethodPut, signed, bytes.NewReader(encoded.Bytes())))
	if reply.Code != http.StatusCreated {
		t.Fatalf("upload = %d", reply.Code)
	}
	engineSQL(t, st, `INSERT INTO log_segments(team,run_id,stream_id,generation,n,stored_bytes,sha256,object_key,start_offset,end_offset)
		VALUES (?,?,?,1,?,?,?,?,?,?)`, subject.Team, subject.RunID, stream, index, encoded.Len(), digest, name, offset, offset+int64(len(lines)))
}

func assertHeldLogLimitFallback(t *testing.T, f heldLogFixture, cursor string, releaseOne func()) {
	t.Helper()
	start := time.Now()
	reply := <-f.request(t, cursor, true)
	fallback := readHeldLogPage(t, reply)
	if reply.Header().Get(localhostwire.LogHeldHeader) != "" || fallback.NextCursor != cursor || time.Since(start) != 0 {
		t.Fatalf("at hold limit: held=%q cursor=%q after %v, want immediate unheld page", reply.Header().Get(localhostwire.LogHeldHeader), fallback.NextCursor, time.Since(start))
	}

	follower, err := client.NewLocalLogFollower(client.EngineOptions{
		URL:  "http://local",
		HTTP: &http.Client{Transport: localHostRoundTripper{f.server.Handler()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	heldReader := follower.(interface {
		ReadHeldLogs(context.Context, string, controllerwire.LogQuery) (controllerwire.LogPage, error)
	})
	start = time.Now()
	clientPage, err := heldReader.ReadHeldLogs(t.Context(), outcomeFixtureRun, controllerwire.LogQuery{Cursor: cursor})
	if err != nil || clientPage.Held || clientPage.NextCursor != cursor || time.Since(start) != 0 {
		t.Fatalf("client at hold limit: page=%+v err=%v after %v, want immediate unheld page", clientPage, err, time.Since(start))
	}

	releaseOne()
	admittedCtx, cancelAdmitted := context.WithCancel(t.Context())
	admitted := f.requestContext(admittedCtx, cursor, true)
	defer func() {
		cancelAdmitted()
		<-admitted
	}()
	synctest.Wait()
	select {
	case reply := <-admitted:
		t.Fatalf("after releasing a hold, next request did not wait: %d held=%q %s", reply.Code, reply.Header().Get(localhostwire.LogHeldHeader), reply.Body)
	default:
	}
}

func TestHeldLogPageFallsBackAtCallerLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		first := readHeldLogPage(t, <-f.request(t, "", false))
		cancels := make([]context.CancelFunc, 0, maxHeldLogsPerCaller)
		held := make([]<-chan *httptest.ResponseRecorder, 0, maxHeldLogsPerCaller)
		defer func() {
			for _, cancel := range cancels {
				cancel()
			}
			for _, ans := range held {
				<-ans
			}
		}()
		for range maxHeldLogsPerCaller {
			ctx, cancel := context.WithCancel(t.Context())
			cancels = append(cancels, cancel)
			held = append(held, f.holdContext(t, ctx, first.NextCursor))
		}
		assertHeldLogLimitFallback(t, f, first.NextCursor, func() {
			cancels[0]()
			<-held[0]
			cancels = cancels[1:]
			held = held[1:]
		})
	})
}

func TestHeldLogPageFallsBackAtTeamLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		f.server.snapshotHolds = newSnapshotHolds(1, 2)
		first := readHeldLogPage(t, <-f.request(t, "", false))
		ctx, cancel := context.WithCancel(t.Context())
		held := f.holdContext(t, ctx, first.NextCursor)
		released := false
		defer func() {
			if !released {
				cancel()
				<-held
			}
		}()
		assertHeldLogLimitFallback(t, f, first.NextCursor, func() {
			released = true
			cancel()
			<-held
		})
	})
}

func TestHeldLogPageFallsBackAtControllerLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newHeldLogFixture(t)
		f.server.snapshotHolds = newSnapshotHolds(2, 2)
		_, releaseOther, ok := f.server.snapshotHolds.admit("other")
		if !ok {
			t.Fatal("failed to reserve foreign team hold")
		}
		defer releaseOther()
		first := readHeldLogPage(t, <-f.request(t, "", false))
		ctx, cancel := context.WithCancel(t.Context())
		held := f.holdContext(t, ctx, first.NextCursor)
		defer func() {
			cancel()
			<-held
		}()
		assertHeldLogLimitFallback(t, f, first.NextCursor, releaseOther)
	})
}
